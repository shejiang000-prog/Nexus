"""Run one synthetic transport trial in a fresh, empty Linux network namespace."""
import argparse
import contextlib
import http.server
import os
from pathlib import Path
import socket
import socketserver
import ssl
import subprocess
import sys
import tempfile
import threading
import time

HERE = Path(__file__).resolve()
PAGES = {
    "/": b'<link rel="stylesheet" href="/style.css"><img src="/pixel.svg">',
    "/style.css": b"img{width:16px}",
    "/pixel.svg": b'<svg xmlns="http://www.w3.org/2000/svg"><circle r="8"/></svg>',
}


class Page(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def setup(self):
        # A stranded H3 CONNECT can reach this port without ever sending TLS.
        # Perform each handshake in its own worker, keeping accept available to H2.
        self.request = self.server.tls.wrap_socket(self.request, server_side=True)
        super().setup()

    def do_GET(self):
        data = PAGES[self.path]
        self.send_response(200)
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def log_message(self, *args):
        pass


class Echo(socketserver.BaseRequestHandler):
    def handle(self):
        try:
            while data := self.request.recv(65536):
                self.request.sendall(data)
        except OSError:
            pass


def origin():
    echo = socketserver.ThreadingTCPServer(("127.0.0.1", 32554), Echo)
    threading.Thread(target=echo.serve_forever, daemon=True).start()
    server = http.server.ThreadingHTTPServer(("127.0.0.1", 32443), Page)
    ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    ctx.load_cert_chain("server.pem", "server.key")
    server.tls = ctx
    server.serve_forever()


def run(*args):
    subprocess.run(args, check=True, stdout=subprocess.DEVNULL)


@contextlib.contextmanager
def child(args, **kwargs):
    p = subprocess.Popen(args, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, **kwargs)
    try:
        yield p
    finally:
        p.terminate()
        p.wait(timeout=5)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for arg in ("client", "gate", "node", "dest"):
        parser.add_argument(arg, type=Path)
    parser.add_argument("direction", choices=("up", "down", "both"))
    parser.add_argument("trial", type=int)
    parser.add_argument("hold", type=int)
    parser.add_argument("--cold-pair", nargs=2, metavar=("SECOND_CLIENT", "SECOND_TRACE"))
    args = parser.parse_args()
    if {name for _, name in socket.if_nameindex()} != {"lo"}:
        raise RuntimeError("fresh private netns required")

    sys.path.insert(0, str(HERE.parents[3] / "tools"))
    from lab_identity import generate

    with contextlib.ExitStack() as stack:
        root = Path(stack.enter_context(tempfile.TemporaryDirectory()))
        keys = root / "keys"
        generate(keys)
        peer = stack.enter_context(child(["unshare", "-n", "sleep", "infinity"]))
        for _ in range(100):
            if os.readlink(f"/proc/{peer.pid}/ns/net") != os.readlink("/proc/self/ns/net"):
                break
            time.sleep(0.01)
        else:
            raise RuntimeError("peer netns")

        ns = ["nsenter", "-n", "-t", str(peer.pid), "--"]
        run("ip", "link", "add", "m5c", "type", "veth", "peer", "name", "m5s", "netns", str(peer.pid))
        for prefix, dev, ip in (([], "m5c", "192.0.2.1/30"), (ns, "m5s", "192.0.2.2/30")):
            run(*prefix, "ip", "link", "set", "lo", "up")
            run(*prefix, "ip", "addr", "add", ip, "dev", dev)
            run(*prefix, "ip", "link", "set", dev, "up")
            run(*prefix, "tc", "qdisc", "add", "dev", dev, "root", "netem", "delay", "90ms")
            run(*prefix, "nft", "add", "table", "inet", "matrix")

        site = stack.enter_context(child([*ns, sys.executable, HERE, "origin"], cwd=keys))
        node = stack.enter_context(child(
            [*ns, args.gate, "server"], cwd=keys, env=dict(os.environ, LAB_NODE=str(args.node))))
        for _ in range(100):
            if node.poll() is not None or site.poll() is not None:
                raise RuntimeError("fixture startup")
            listening = subprocess.check_output([*ns, "ss", "-ntl"], text=True)
            if all(":" + str(port) in listening for port in (31443, 32443, 32554)):
                break
            time.sleep(0.05)
        else:
            raise RuntimeError("node not listening")
        clients = [(args.client, args.dest)]
        if args.cold_pair:
            clients.append(tuple(map(Path, args.cold_pair)))
        for client, dest in clients:
            phase = (args.trial * 137) % 500
            with dest.open("x") as trace:
                subprocess.run([client, args.direction, str(args.hold), str(phase)],
                               cwd=keys, stdout=trace, stderr=trace, timeout=100, check=True,
                               env=dict(os.environ, M5_PEER=str(peer.pid),
                                        M5_COLD_ONLY=str(int(bool(args.cold_pair)))))


if __name__ == "__main__":
    if sys.argv[1:] == ["origin"]:
        origin()
    else:
        main()
