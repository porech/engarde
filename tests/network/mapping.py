"""One private test NAT for a single client uplink. Commands arrive on stdin."""

import json
import selectors
import socket
import sys
from collections import Counter

backend = ("127.0.0.1", 59501)
front = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
front.bind((sys.argv[1], 59502))
poll = selectors.DefaultSelector()
poll.register(front, selectors.EVENT_READ, "front")
poll.register(sys.stdin, selectors.EVENT_READ, "command")
outside = None
inside = None
drop = Counter()
seen = Counter()


def rebind(ip):
    global outside
    new = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    new.bind((ip, 0))
    new.connect(backend)
    if outside is not None:
        poll.unregister(outside)
        outside.close()
    outside = new
    poll.register(outside, selectors.EVENT_READ, "outside")


rebind("127.20.0.1")
print("ready", flush=True)
while True:
    for event, _ in poll.select():
        if event.data == "command":
            line = sys.stdin.readline()
            if not line:
                sys.exit(0)
            cmd = json.loads(line)
            if "ip" in cmd:
                rebind(cmd["ip"])
            if "drop" in cmd:
                drop.update(cmd["drop"])
            print(json.dumps({"outside": outside.getsockname(), "dropped": seen}), flush=True)
            continue
        if event.data == "front":
            data, inside = front.recvfrom(65535)
        else:
            try:
                data = outside.recv(65535)
            except ConnectionRefusedError:
                continue
        kind = str(data[5]) if len(data) >= 8 and data[:4] == b"ENGD" else "data"
        if drop[kind] > 0:
            drop[kind] -= 1
            seen[kind] += 1
        elif event.data == "front":
            try:
                outside.send(data)
            except ConnectionRefusedError:
                pass
        elif inside:
            front.sendto(data, inside)
