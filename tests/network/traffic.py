"""Small sequence-numbered UDP probe, run inside a disposable WireGuard namespace."""

import argparse
import socket
import struct
import threading
import time
from pathlib import Path

PORT = 30001
HEADER = struct.Struct("!III")
SIZES = (32, 500, 1392)  # UDP payloads up to the WireGuard MTU of 1420.


def packet(run, seq):
    size = SIZES[seq % len(SIZES)]
    return HEADER.pack(run, seq, size) + bytes([(run + seq) % 256]) * (size - HEADER.size)


def echo_server(ip):
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as listener:
        listener.bind((ip, PORT))
        listener.listen()
        while True:
            conn, _ = listener.accept()
            with conn:
                while data := conn.recv(65536):
                    conn.sendall(data)


def tcp(ip, duration):
    # Keep one connection throughout the outage. Every response is checked.
    with socket.create_connection((ip, PORT), timeout=duration + 15) as conn, conn.makefile("rb") as stream:
        start = time.monotonic()
        count = 0
        longest = 0
        while time.monotonic() - start < duration or count < 10:
            data = packet(1, count)
            before = time.monotonic()
            conn.sendall(data)
            assert stream.read(len(data)) == data
            longest = max(longest, time.monotonic() - before)
            count += 1
            time.sleep(0.01)
        print(f"same TCP connection: {count} echoes, longest pause {longest:.2f}s")


def receive(ip):
    threading.Thread(target=echo_server, args=(ip,), daemon=True).start()
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as sock:
        sock.bind((ip, PORT))
        with Path("/tmp/received").open("w", buffering=1) as log:
            while True:
                data, peer = sock.recvfrom(65535)
                run, seq, size = HEADER.unpack_from(data)
                valid = len(data) == size and data == packet(run, seq)
                print(run, seq, time.monotonic_ns(), peer[0], int(valid), file=log)


def send(ip, run, count, rate, at_ns=0):
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as sock:
        if at_ns:
            time.sleep(max(0, (at_ns - time.monotonic_ns()) / 1e9))
        start = time.monotonic()
        print(time.monotonic_ns(), flush=True)
        for seq in range(count):
            deadline = start + seq / rate
            time.sleep(max(0, deadline - time.monotonic()))
            sock.sendto(packet(run, seq), (ip, PORT))


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("action", choices=["send", "receive", "tcp"])
    parser.add_argument("ip")
    parser.add_argument("args", type=int, nargs="*")
    args = parser.parse_args()
    {"send": send, "receive": receive, "tcp": tcp}[args.action](args.ip, *args.args)
