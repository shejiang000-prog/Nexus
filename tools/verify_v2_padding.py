"""Analyze V2 TLS-in-TLS wire captures and verify padding effectiveness gates."""
import argparse
from collections import Counter
import csv
from pathlib import Path
import statistics
import sys


def parse_ints(s):
    if not s:
        return []
    return [int(x) for x in s.split(";") if x]


def quantile(values, q):
    if not values:
        return 0
    s = sorted(values)
    idx = min(len(s) - 1, max(0, int(round(q * (len(s) - 1)))))
    return s[idx]


def strip_leading_control(outer_recs, carrier):
    """Drop leading small CONNECT / 200 HEADERS records (<120 B) before the
    opening TLS handshake data flight."""
    i = 0
    n = len(outer_recs)
    # At most 2 leading control records (e.g. HEADERS + WINDOW_UPDATE/SETTINGS).
    while i < n and i < 2 and outer_recs[i] < 140:
        i += 1
    return outer_recs[i:]


def flight_deltas(outer_recs, inner_len, carrier):
    """Compute (outer_handshake_flight_len - inner_len) for the opening data flight."""
    data = strip_leading_control(outer_recs, carrier)
    if not data:
        return []
    out = [data[0] - inner_len]
    if carrier == "h3":
        # A single QUIC PMTUD probe (~1400 B) may occasionally precede the first data packet.
        if len(data) >= 2:
            out.append(data[1] - inner_len)
        # Inner flights exceeding a single QUIC packet MTU (~1200 B) split across 2 packets.
        if inner_len >= 1200:
            if len(data) >= 2:
                out.append(data[0] + data[1] - inner_len)
            if len(data) >= 3:
                out.append(data[1] + data[2] - inner_len)
    return [d for d in out if 0 <= d <= 1024]


def calibrate_small_set(rows, dir_key, inner_key, carrier, top_k=2, tol=2):
    """Learn a small fixed offset set S from unpadded tunnels' opening handshake flight."""
    counts = Counter()
    for r in rows:
        inner = int(r[inner_key])
        outer = parse_ints(r[dir_key])
        for d in set(flight_deltas(outer, inner, carrier)):
            if d <= 256:
                counts[d] += 1
    # Keep only modes that occur in >= 10% of unpadded tunnels (up to top_k).
    min_support = max(1, int(0.10 * len(rows)))
    modes = [d for d, c in counts.most_common(top_k) if c >= min_support]
    fixed = set()
    for m in modes:
        for delta in range(-tol, tol + 1):
            if m + delta >= 0:
                fixed.add(m + delta)
    return modes, fixed


def matches_set(outer_recs, inner_len, fixed_set, carrier):
    for d in flight_deltas(outer_recs, inner_len, carrier):
        if d in fixed_set:
            return True
    return False


def first_data_record(outer_recs, carrier):
    """Extract the first outer data record length (skipping small CONNECT HEADERS)."""
    data = strip_leading_control(outer_recs, carrier)
    return data[0] if data else 0


def analyze(out_dir: Path):
    tunnels_path = out_dir / "tunnels.csv"
    bulk_path = out_dir / "bulk10mb.csv"

    with tunnels_path.open(newline="") as f:
        rows = list(csv.DictReader(f))
    with bulk_path.open(newline="") as f:
        bulk_rows = list(csv.DictReader(f))

    failed = False
    print("=== TLS-in-TLS Detector & Outer Length Distribution ===")
    for carrier in ("h2", "h3"):
        unpad = [r for r in rows if r["carrier"] == carrier and r["mode"] == "unpadded"]
        pad = [r for r in rows if r["carrier"] == carrier and r["mode"] == "padded"]
        if not unpad or not pad:
            print(f"[{carrier}] missing data")
            failed = True
            continue

        # Calibrate small fixed offset sets on unpadded tunnels.
        up_modes, up_set = calibrate_small_set(unpad, "out_up_recs", "in_up_0", carrier, top_k=3, tol=2)
        dn_modes, dn_set = calibrate_small_set(unpad, "out_dn_recs", "in_dn_flight", carrier, top_k=3, tol=2)

        def eval_set(dataset):
            up_hits = 0
            dn_hits = 0
            either_hits = 0
            both_hits = 0
            for r in dataset:
                u = matches_set(parse_ints(r["out_up_recs"]), int(r["in_up_0"]), up_set, carrier)
                d = matches_set(parse_ints(r["out_dn_recs"]), int(r["in_dn_flight"]), dn_set, carrier)
                up_hits += int(u)
                dn_hits += int(d)
                either_hits += int(u or d)
                both_hits += int(u and d)
            n = len(dataset)
            return {
                "n": n,
                "up": up_hits / n,
                "dn": dn_hits / n,
                "either": either_hits / n,
                "both": both_hits / n,
            }

        u_res = eval_set(unpad)
        p_res = eval_set(pad)

        # Wire overhead per flow (padded median total outer bytes - unpadded median total outer bytes).
        unpad_wire = [int(r["out_up_bytes"]) + int(r["out_dn_bytes"]) for r in unpad]
        pad_wire = [int(r["out_up_bytes"]) + int(r["out_dn_bytes"]) for r in pad]
        flow_delta_med = statistics.median(pad_wire) - statistics.median(unpad_wire)
        flow_delta_max = max(pad_wire) - min(unpad_wire)

        # Distribution of first outer data record length (uplink and downlink).
        up_unpad_r0 = [first_data_record(parse_ints(r["out_up_recs"]), carrier) for r in unpad]
        up_pad_r0 = [first_data_record(parse_ints(r["out_up_recs"]), carrier) for r in pad]
        dn_unpad_r0 = [first_data_record(parse_ints(r["out_dn_recs"]), carrier) for r in unpad]
        dn_pad_r0 = [first_data_record(parse_ints(r["out_dn_recs"]), carrier) for r in pad]

        print(f"\n[{carrier.upper()}] n={u_res['n']} unpadded / {p_res['n']} padded")
        print(f"  Calibrated fixed sets: up_modes={up_modes} (|S|={len(up_set)}), dn_modes={dn_modes} (|S|={len(dn_set)})")
        print(f"  Unpadded detect rate: up={u_res['up']*100:.2f}% dn={u_res['dn']*100:.2f}% either={u_res['either']*100:.2f}% both={u_res['both']*100:.2f}%")
        print(f"  Padded   detect rate: up={p_res['up']*100:.2f}% dn={p_res['dn']*100:.2f}% either={p_res['either']*100:.2f}% both={p_res['both']*100:.2f}%")
        print(f"  Per-flow outer wire delta: median={flow_delta_med:.0f} B, worst_spread={flow_delta_max:.0f} B (limit <= 4096 B)")
        print(f"  Outer UP rec0 unpadded: unique={len(set(up_unpad_r0))} min={min(up_unpad_r0)} p50={quantile(up_unpad_r0,0.5)} max={max(up_unpad_r0)}")
        print(f"  Outer UP rec0 padded  : unique={len(set(up_pad_r0))} min={min(up_pad_r0)} p10={quantile(up_pad_r0,0.1)} p25={quantile(up_pad_r0,0.25)} p50={quantile(up_pad_r0,0.5)} p75={quantile(up_pad_r0,0.75)} p90={quantile(up_pad_r0,0.9)} max={max(up_pad_r0)}")
        print(f"  Outer DN rec0 unpadded: unique={len(set(dn_unpad_r0))} min={min(dn_unpad_r0)} p50={quantile(dn_unpad_r0,0.5)} max={max(dn_unpad_r0)}")
        print(f"  Outer DN rec0 padded  : unique={len(set(dn_pad_r0))} min={min(dn_pad_r0)} p10={quantile(dn_pad_r0,0.1)} p25={quantile(dn_pad_r0,0.25)} p50={quantile(dn_pad_r0,0.5)} p75={quantile(dn_pad_r0,0.75)} p90={quantile(dn_pad_r0,0.9)} max={max(dn_pad_r0)}")

        if u_res["either"] < 0.95 or u_res["up"] < 0.95 or u_res["dn"] < 0.95:
            print(f"  FAIL: unpadded detector recall < 95% on {carrier}!")
            failed = True
        if p_res["either"] > 0.05:
            print(f"  FAIL: padded detector recall > 5% on {carrier}!")
            failed = True
        if flow_delta_med > 4096:
            print(f"  FAIL: per-flow padding overhead > 4096 B on {carrier}!")
            failed = True

    print("\n=== 10 MiB Download Extra Wire Bytes ===")
    for carrier in ("h2", "h3"):
        u = next((r for r in bulk_rows if r["carrier"] == carrier and r["mode"] == "unpadded"), None)
        p = next((r for r in bulk_rows if r["carrier"] == carrier and r["mode"] == "padded"), None)
        if not u or not p:
            failed = True
            continue
        u_tot = int(u["out_up_bytes"]) + int(u["out_dn_bytes"])
        p_tot = int(p["out_up_bytes"]) + int(p["out_dn_bytes"])
        extra = p_tot - u_tot
        pct = 100.0 * extra / int(u["body_bytes"])
        print(f"  [{carrier.upper()}] unpadded={u_tot} B, padded={p_tot} B, extra={extra:+d} B ({pct:+.4f}%, limit <= 0.50%)")
        if pct > 0.5:
            print(f"  FAIL: 10 MiB extra bytes > 0.5% on {carrier}!")
            failed = True

    if failed:
        sys.exit(1)
    print("\nALL TLS-IN-TLS DETECTOR AND OVERHEAD GATES PASSED!")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("out_dir", type=Path)
    args = parser.parse_args()
    analyze(args.out_dir)
