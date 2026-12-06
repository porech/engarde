"""Count outgoing WireGuard transport packets on each physical IPv4 destination."""

import collections
import json
import socket
import struct
import sys
import time
from pathlib import Path

sock = socket.socket(socket.AF_PACKET, socket.SOCK_RAW, socket.htons(3))
sock.settimeout(0.1)
counts = collections.Counter()
Path("/tmp/capture.ready").touch()
deadline = time.monotonic() + float(sys.argv[1])
while time.monotonic() < deadline:
    try:
        packet, (_, _, direction, *_) = sock.recvfrom(65535)
    except TimeoutError:
        continue
    if direction != socket.PACKET_OUTGOING or packet[12:14] != b"\x08\x00":
        continue
    udp = 14 + (packet[14] & 15) * 4
    if packet[23] != 17 or len(packet) < udp + 12:
        continue
    if (
        struct.unpack_from("!H", packet, udp)[0] != 51820
        or packet[udp + 8 : udp + 12] != b"\x04\x00\x00\x00"
    ):
        continue
    # WireGuard also emits autonomous encrypted keepalives on idle peers.
    # Their UDP length is exactly 8 (UDP) + 32 (WireGuard). A ping is larger.
    if struct.unpack_from("!H", packet, udp + 4)[0] > 40:
        counts[socket.inet_ntoa(packet[30:34])] += 1
print(json.dumps(counts))
