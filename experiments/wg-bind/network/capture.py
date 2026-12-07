"""Count WireGuard transport packets per physical IPv4 path and wire format."""

import collections
import json
import socket
import struct
import sys
import time
from pathlib import Path

sock = socket.socket(socket.AF_PACKET, socket.SOCK_RAW, socket.htons(3))
sock.settimeout(0.1)
mixed = "--mixed" in sys.argv
counts = collections.Counter()
uplinks = collections.Counter()
Path("/tmp/capture.ready").touch()
deadline = time.monotonic() + float(sys.argv[1])
while time.monotonic() < deadline:
    try:
        packet, (_, _, direction, *_) = sock.recvfrom(65535)
    except TimeoutError:
        continue
    if packet[12:14] != b"\x08\x00":
        continue
    udp = 14 + (packet[14] & 15) * 4
    if packet[23] != 17 or len(packet) < udp + 12:
        continue
    src_port, dst_port, size = struct.unpack_from("!HHH", packet, udp)
    if size <= 40:  # Skip WireGuard keepalives.
        continue
    header = packet[udp + 8 : udp + 12]
    if direction == socket.PACKET_OUTGOING:
        if src_port == 51820 and header == b"\x04\x00\x00\x00":
            counts[socket.inet_ntoa(packet[30:34])] += 1
    elif mixed and dst_port == 51820 and header[:3] == b"\x04\x00\x00":
        source = socket.inet_ntoa(packet[26:30])
        uplinks[f"{source}/{header[3]:02x}"] += 1
print(json.dumps({"down": counts, "up": uplinks} if mixed else counts))
