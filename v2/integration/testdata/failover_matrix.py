"""Build, run and summarize the isolated M5 transport matrix. See the M5 handoff."""
import argparse
from concurrent.futures import ThreadPoolExecutor
import csv
import math
import os
from pathlib import Path
import shutil
import statistics
import subprocess
import sys

HERE = Path(__file__).resolve().parent
DIRECTIONS = ("up", "down", "both")
MODES = ("baseline", "candidate", "application")
TRIALS = 20


def build(scratch, baseline, candidate):
    scratch.mkdir(parents=True)  # Require a new directory outside both checkouts.
    env = dict(os.environ, GOPROXY="off", GOSUMDB="off", GOTOOLCHAIN="local")
    patch = scratch / "patch"
    subprocess.run([sys.executable, candidate / "tools/prepare_v2.py", patch], env=env, check=True)
    modflag = "-modfile=" + str(patch / "v2.mod")

    for name, checkout in (("baseline", baseline), ("candidate", candidate)):
        stage = scratch / (name + "-src")
        shutil.copytree(checkout / "v2", stage)
        if name == "baseline":
            for artifact, source in (("gate", HERE / "gate.go"), ("node", "./cmd/nexus-node")):
                subprocess.run(["go", "build", modflag, "-o", scratch / artifact, source],
                               cwd=stage, env=env, check=True)
            selector = stage / "transport/selector.go"
            text = selector.read_text()
            anchor = "\t\tweak++\n"
            if text.count(anchor) != 1:
                raise RuntimeError("unexpected baseline selector source")
            selector.write_text(text.replace(anchor, anchor +
                '\t\tif weak == 1 { trace("weak_window", l.kind, "") }\n'))

        # Exercise Android's selector branch in a Linux netns without a real VPN.
        client = stage / "transport/client.go"
        text = client.read_text()
        anchor = 'runtime.GOOS == "android" && c.Protect != nil'
        if text.count(anchor) != 1:
            raise RuntimeError("unexpected platform selector source")
        if name == "candidate":
            subprocess.run(["go", "build", "-tags=nexuslab", modflag, "-o", scratch / "native",
                            HERE / "failover.go"], cwd=stage, env=env, check=True)
        client.write_text(text.replace(anchor,
            '(runtime.GOOS == "android" || labTrace) && c.Protect != nil'))
        subprocess.run(["go", "build", "-tags=nexuslab", modflag, "-o", scratch / name,
                        HERE / "failover.go"], cwd=stage, env=env, check=True)


def run(bins, output, mode, workers):
    dest = output / mode
    dest.mkdir(parents=True)
    app = mode in ("application", "native")
    client = bins / (mode if mode in ("baseline", "native") else "candidate")

    def trial(pair):
        num, direction = pair
        name = f"{direction}-{num}"
        cmd = ["unshare", "-n", sys.executable, HERE / "failover.py",
               client, bins / "gate", bins / "node", dest / (name + ".trace"),
               direction, str(num), "-1" if app else "15"]
        env = dict(os.environ, GOMAXPROCS="2", M5_APPLICATION=str(int(app)),
                   M5_RELEASE_MS=str((num - 1) * 400))
        result = subprocess.run(cmd, env=env, capture_output=True)
        if result.returncode != 0:
            (dest / (name + ".error")).write_bytes(result.stderr)
        print(mode, name, result.returncode, flush=True)
        return result.returncode

    pairs = [(i, d) for i in range(1, TRIALS + 1) for d in DIRECTIONS]
    with ThreadPoolExecutor(max_workers=workers) as pool:
        results = list(pool.map(trial, pairs))
    return any(results)


def cold_pairs(bins, output):
    # A single worker, on the same node/fixture per pair. Alternate the first
    # binary in each direction to balance startup warming across versions.
    for version in ("baseline", "candidate"):
        (output / "cold" / version).mkdir(parents=True)
    for num in range(1, TRIALS + 1):
        for direction in DIRECTIONS:
            versions = ["baseline", "candidate"]
            if num % 2 == 0:
                versions.reverse()
            a, b = versions
            file = f"{direction}-{num}.trace"
            cmd = ["unshare", "-n", sys.executable, HERE / "failover.py",
                   bins / a, bins / "gate", bins / "node", output / "cold" / a / file,
                   direction, str(num), "0", "--cold-pair", bins / b, output / "cold" / b / file]
            subprocess.run(cmd, env=dict(os.environ, GOMAXPROCS="2"), check=True)
    rows = []
    for direction in DIRECTIONS:
        for num in range(1, TRIALS + 1):
            row = {"direction": direction, "trial": num, "first": "baseline" if num % 2 else "candidate"}
            for version in ("baseline", "candidate"):
                path = output / "cold" / version / f"{direction}-{num}.trace"
                row[version] = timeline(path)["cold_echo_s"]
                if row[version] is None:
                    raise RuntimeError(f"incomplete cold-start sample: {path}")
            row["difference_s"] = round(row["candidate"] - row["baseline"], 6)
            rows.append(row)
    with (output / "cold.csv").open("x", newline="") as file:
        writer = csv.DictWriter(file, fieldnames=rows[0], lineterminator="\n")
        writer.writeheader()
        writer.writerows(rows)


def timeline(path):
    events = []
    if path.exists():
        for line in path.read_text().splitlines():
            fields = line.split("\t")
            if len(fields) >= 3 and fields[0].isdigit():
                events.append((int(fields[0]), fields[1], fields[2]))
    events.sort()

    def times(names, lane=None, start=0, end=math.inf):
        return [t for t, name, kind in events if name in names.split("|")
                and (lane is None or kind == lane) and start <= t <= end]

    def first(*args, **kwargs):
        return next(iter(times(*args, **kwargs)), None)

    def last(*args, **kwargs):
        return next(reversed(times(*args, **kwargs)), None)

    def seconds(a, b):
        return round((a - b) / 1e9, 6) if a is not None and b is not None else None

    cold = first("cold_start")
    block = first("block")
    unblock = first("unblock")
    h3 = first("selected", "h3")
    switch = first("selected", "h2", start=h3 or math.inf)
    start = h3 or math.inf
    end = switch or math.inf
    weak = first("weak_window", "h3", block or math.inf, end)
    if weak is None:
        weak = last("weak_window", "h3", start, end)
    # Retained standby sockets may already be authenticated before the fault.
    # A GET qualifies at authenticated headers, before the throughput sample finishes.
    h2_dial = last("dial_ok", "h2", start, end)
    auth = first("head_ok|health_headers_ok", "h2", h2_dial or math.inf, end)
    last_auth = last("head_ok|health_headers_ok", "h2", h2_dial or math.inf, end)
    fail = last("h3_failed|h3_degraded", "h3", start, end)
    get_no_headers = last("health_no_headers", "h3", block or math.inf, end)
    timeout = last("h3_probe_timeout", "h3", start, end)
    recovered = first("selected", "h3", start=unblock or math.inf)
    return {
        "cold_echo_s": seconds(first("cold_echo"), cold),
        "block_s": 0 if block is not None else None,
        "weak_s": seconds(weak, block),
        "h3_probe_timeout_s": seconds(timeout, block),
        "h3_get_no_headers_s": seconds(get_no_headers, block),
        "h3_fail_s": seconds(fail, block),
        "h2_auth_s": seconds(auth, block),
        "h2_last_auth_s": seconds(last_auth, block),
        "switch_s": seconds(switch, block),
        "echo_start_s": seconds(first("new_echo_start"), block),
        "echo_s": seconds(first("new_echo"), block),
        "page_start_s": seconds(first("page_complete_start"), block),
        "page_s": seconds(first("page_complete"), block),
        "echo_retries": len(times("new_echo_retry")),
        "page_retries": len(times("page_complete_retry")),
        "probe_datagram_dropped_s": seconds(first("recovery_packet_dropped"), block),
        "unblock_s": seconds(unblock, block),
        "recover_s": seconds(recovered, unblock),
        "probes_failed": len(times("recovery_fail", "h3", switch or math.inf, unblock or 0)),
        "status": "ok" if first("returned") and not path.with_suffix(".error").exists() else "failed",
    }


def report(output, csvpath):
    rows = []
    modes = (*MODES, "native") if (output / "native").exists() else MODES
    for mode in modes:
        for direction in DIRECTIONS:
            cells = []
            for i in range(1, TRIALS + 1):
                path = output / mode / f"{direction}-{i}.trace"
                row = dict(version=mode, direction=direction, trial=i, **timeline(path))
                cells.append(row)
            rows.extend(cells)
            print(mode, direction, "failed", sum(row["status"] != "ok" for row in cells))
            for key in ("cold_echo_s", "echo_s", "page_s", "recover_s"):
                # A missing completion counts as infinite elapsed time in the ranks.
                values = sorted(row[key] if row[key] is not None else math.inf for row in cells)
                p95 = values[math.ceil(TRIALS * 0.95) - 1]
                print(f"  {key}: {statistics.median(values):.3f} / {p95:.3f} (max {max(values):.3f})")
    with csvpath.open("w", newline="") as f:
        writer = csv.DictWriter(f, fieldnames=rows[0], lineterminator="\n")
        writer.writeheader()
        writer.writerows(rows)
    return any(row["status"] != "ok" for row in rows)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    cmds = parser.add_subparsers(dest="command", required=True)
    builds = cmds.add_parser("build")
    runs = cmds.add_parser("run")
    cold = cmds.add_parser("cold-pairs")
    reports = cmds.add_parser("report")
    for cmd, names in ((builds, ["scratch", "baseline", "candidate"]),
                       (runs, ["bins", "output"]), (cold, ["bins", "output"]),
                       (reports, ["output", "csvpath"])):
        for name in names:
            cmd.add_argument(name, type=lambda value: Path(value).resolve())
    runs.add_argument("mode", choices=(*MODES, "native"))
    runs.add_argument("--workers", type=int, default=12)
    args = parser.parse_args()
    if args.command == "build":
        build(args.scratch, args.baseline, args.candidate)
    elif args.command == "run":
        sys.exit(run(args.bins, args.output, args.mode, args.workers))
    elif args.command == "cold-pairs":
        cold_pairs(args.bins, args.output)
    else:
        sys.exit(report(args.output, args.csvpath))
