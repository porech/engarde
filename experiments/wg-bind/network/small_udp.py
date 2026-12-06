"""Small, open-loop UDP echo with sequence validation and one RTT per reply."""

import json
import math
import select
import socket
import statistics
import struct
import sys
import time

server = ("10.241.0.1", 19191)
sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
if sys.argv[1] == "server":
    sock.bind(server)
    while True:
        data, peer = sock.recvfrom(1024)
        sock.sendto(data, peer)
else:
    sock.connect(server)
    sent, received = [], {}
    duplicates = 0
    count, interval = 600, 0.01
    start = time.monotonic()
    while True:
        now = time.monotonic()
        if len(sent) < count and now >= start + len(sent) * interval:
            seq = len(sent)
            sent.append(now)
            sock.send(struct.pack("!I", seq) + bytes(28))
        next_send = (
            start + len(sent) * interval
            if len(sent) < count
            else start + count * interval + 0.5
        )
        if len(sent) == count and (now >= next_send or len(received) == count):
            break
        if select.select([sock], [], [], max(0, next_send - time.monotonic()))[0]:
            data = sock.recv(1024)
            assert len(data) == 32 and data[4:] == bytes(28)
            seq = struct.unpack_from("!I", data)[0]
            assert seq < len(sent)
            if seq in received:
                duplicates += 1
            else:
                received[seq] = (time.monotonic() - sent[seq]) * 1000
    rtt = sorted(received.values())
    print(
        json.dumps(
            {
                "sent": count,
                "received": len(rtt),
                "duplicates": duplicates,
                "p50_ms": statistics.median(rtt),
                "p99_ms": rtt[math.ceil(0.99 * len(rtt)) - 1],
            }
        )
    )
