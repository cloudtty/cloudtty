#!/usr/bin/env python3
"""End-to-end WebSocket smoke test for a cloudtty sandbox-exec bridge.

Exercises the same wire protocol as the embedded ttyd/xterm frontend:
  - first-frame output (takeover replay / prompt)
  - command execution over the native PTY
  - live resize
  - Ctrl-C via the PTY ^C byte
  - takeover by a second browser connection

Usage:
    python3 hack/sandbox-ws-smoke.py --host 172.16.176.13 --port 31531
    python3 hack/sandbox-ws-smoke.py --host 127.0.0.1 --port 18093 --expect-403

Exit code is 0 when all checks pass, 1 otherwise.
"""
import argparse
import base64
import os
import re
import socket
import struct
import sys
import time


class WSClient:
    def __init__(self, host, port, path="/ws", timeout=10):
        self.sock = socket.create_connection((host, port), timeout=timeout)
        self.sock.settimeout(timeout)
        key = base64.b64encode(os.urandom(16)).decode()
        req = (
            f"GET {path} HTTP/1.1\r\n"
            f"Host: {host}:{port}\r\n"
            "Upgrade: websocket\r\n"
            "Connection: Upgrade\r\n"
            f"Sec-WebSocket-Key: {key}\r\n"
            "Sec-WebSocket-Version: 13\r\n"
            "Sec-WebSocket-Protocol: tty\r\n\r\n"
        )
        self.sock.sendall(req.encode())
        header = b""
        while b"\r\n\r\n" not in header:
            chunk = self.sock.recv(4096)
            if not chunk:
                raise RuntimeError("connection closed during WS handshake")
            header += chunk
        status = header.split(b"\r\n", 1)[0].decode(errors="replace")
        if " 101 " not in status:
            raise RuntimeError(f"WS handshake failed: {status}")
        # Keep any bytes received after the HTTP header (unlikely but possible).
        self.pending = header.split(b"\r\n\r\n", 1)[1]

    def send(self, opcode, data):
        mask = os.urandom(4)
        n = len(data)
        if n < 126:
            head = bytes([0x80 | opcode, 0x80 | n])
        elif n < 65536:
            head = bytes([0x80 | opcode, 0x80 | 126]) + struct.pack(">H", n)
        else:
            head = bytes([0x80 | opcode, 0x80 | 127]) + struct.pack(">Q", n)
        masked = bytes(b ^ mask[i % 4] for i, b in enumerate(data))
        self.sock.sendall(head + mask + masked)

    def send_text(self, data):
        self.send(1, data)

    def send_binary(self, data):
        self.send(2, data)

    def _recv_exact(self, n):
        buf = self.pending[:n]
        self.pending = self.pending[n:]
        while len(buf) < n:
            chunk = self.sock.recv(n - len(buf))
            if not chunk:
                raise EOFError("connection closed")
            buf += chunk
        return buf

    def drain(self, sec=2.0):
        """Collect raw bytes until silence, then parse frames offline.

        Reading frame-by-frame with a short timeout loses bytes when a frame
        arrives in fragments; collecting first avoids that trap.
        """
        self.sock.settimeout(sec)
        raw = b""
        while True:
            try:
                chunk = self.sock.recv(65536)
            except socket.timeout:
                break
            if not chunk:
                break
            raw += chunk
        raw = self.pending + raw
        self.pending = b""
        self.sock.settimeout(10)
        out = b""
        saw_close = False
        off = 0
        while off + 2 <= len(raw):
            op = raw[off] & 0x0F
            n = raw[off + 1] & 0x7F
            off += 2
            if n == 126:
                if off + 2 > len(raw):
                    break
                n = struct.unpack(">H", raw[off:off + 2])[0]
                off += 2
            elif n == 127:
                if off + 8 > len(raw):
                    break
                n = struct.unpack(">Q", raw[off:off + 8])[0]
                off += 8
            if off + n > len(raw):
                break
            data = raw[off:off + n]
            off += n
            if op == 8:
                saw_close = True
            elif op == 2 and data[:1] == b"0":
                out += data[1:]
        return out, saw_close

    def close(self):
        try:
            self.sock.close()
        except OSError:
            pass


def check(name, ok, detail=""):
    print(f"  {name}: {'PASS' if ok else 'FAIL'}  {detail}", flush=True)
    return ok


def open_browser(ws):
    # Match the frontend handshake: text auth frame, then binary resize.
    ws.send_text(b'{"AuthToken":""}')
    ws.send_binary(b"1" + b'{"columns":120,"rows":40}')


def run(args):
    ok_all = True

    if args.expect_403:
        # Restricted sandbox: without a valid traffic token the bridge cannot
        # reach envd and must surface the 403 before any terminal output.
        ws = WSClient(args.host, args.port, args.path)
        try:
            open_browser(ws)
            out, _ = ws.drain(3)
            ok = b"403" in out and b"CUBE_BRIDGE_OK" not in out
            ok_all &= check("restricted sandbox rejects missing token", ok, repr(out[:200]))
        finally:
            ws.close()
        return ok_all

    ws = WSClient(args.host, args.port, args.path)
    try:
        open_browser(ws)
        time.sleep(1.0)
        first, closed = ws.drain(2)
        ok_all &= check("first-frame output (replay/prompt)", len(first) > 0 and not closed,
                        f"{len(first)} bytes" + (" [closed]" if closed else ""))

        ws.send_binary(b"0echo CUBE_BRIDGE_OK_$(uname -r)\r")
        out, _ = ws.drain(3)
        ok_all &= check("command execution", b"CUBE_BRIDGE_OK" in out, repr(out[:200]))

        ws.send_binary(b"1" + b'{"columns":80,"rows":24}')
        time.sleep(1.0)
        ws.send_binary(b"0stty size\r")
        out, _ = ws.drain(3)
        ok_all &= check("resize", bool(re.search(rb"24\s+80", out)), repr(out[:200]))

        # Ctrl-C must interrupt sleep; check the command's *output*, not its
        # line echo — the echoed command line contains the marker even when
        # SIGINT is ignored and the command never executes.
        ws.send_binary(b"0sleep 30\r")
        ws.drain(1)
        ws.send_binary(b"0" + bytes([3]))
        time.sleep(0.5)
        ws.send_binary(b"0echo AFTER_CTRLC_OK\r")
        out, _ = ws.drain(3)
        ok_all &= check("Ctrl-C (sleep)", b"\r\nAFTER_CTRLC_OK\r\n" in out,
                        "PTY ISIG check" if b"\r\nAFTER_CTRLC_OK\r\n" not in out else "")

        # The same check for a long-running foreground command that blocks all
        # later input (and replayed on takeover) if SIGINT is ignored.
        ws.send_binary(b"0tail -f /etc/hostname\r")
        ws.drain(1.5)
        ws.send_binary(b"0" + bytes([3]))
        time.sleep(0.5)
        ws.send_binary(b"0echo AFTER_TAIL_CTRLC_OK\r")
        out, _ = ws.drain(3)
        ok_all &= check("Ctrl-C (tail -f)", b"\r\nAFTER_TAIL_CTRLC_OK\r\n" in out,
                        "SIGINT ignored by foreground command"
                        if b"\r\nAFTER_TAIL_CTRLC_OK\r\n" not in out else "")

        # Takeover: a second browser receives recent output and kicks the first.
        ws2 = WSClient(args.host, args.port, args.path)
        try:
            open_browser(ws2)
            time.sleep(0.8)
            replay, _ = ws2.drain(2)
            ok_all &= check("takeover replay on second window", len(replay) > 0,
                            f"{len(replay)} bytes")
            old_out, old_closed = ws.drain(2)
            ok_all &= check("first window disconnected on takeover", old_closed or not old_out,
                            f"closed={old_closed} leftover={len(old_out)} bytes")
        finally:
            ws2.close()
    finally:
        ws.close()
    return ok_all


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--host", default="127.0.0.1", help="bridge host or NodePort address")
    p.add_argument("--port", type=int, required=True, help="bridge HTTP/NodePort port")
    p.add_argument("--path", default="/ws", help="WebSocket path (default: /ws)")
    p.add_argument("--expect-403", action="store_true",
                   help="assert that a restricted sandbox rejects the missing token")
    args = p.parse_args()
    try:
        ok = run(args)
    except Exception as e:  # noqa: BLE001 - print a clear failure to the operator
        print(f"  ERROR: {e}", flush=True)
        return 1
    print("RESULT:", "PASS" if ok else "FAIL", flush=True)
    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(main())
