"""Two independent peers share a server. Keep both active across outer IPv4 changes."""

import ipaddress
import json
import os
import re
import sys
import time
import uuid
from concurrent.futures import ThreadPoolExecutor
from contextlib import ExitStack
from pathlib import Path

from bench import INTEGRATED, configure
from helpers import IMAGE, address, docker, inside, managed_device, wait_for


def main():
    mixed = "--mixed" in sys.argv
    auto = mixed or "--auto" in sys.argv
    managed = auto or "--managed" in sys.argv
    image = os.environ.get("ENGARDE_TEST_IMAGE", IMAGE)
    shared = mixed or "--shared" in sys.argv
    if auto and not shared:
        raise ValueError("--auto requires --shared for the common remote endpoint test")
    virtual_server = None
    shared_net = "server-" + uuid.uuid4().hex[:8]
    name = "wg-bind-roam-" + uuid.uuid4().hex[:8]
    a, b = [name + tag for tag in ("-a", "-b")]
    server, alice, bob = [name + tag for tag in ("-server", "-alice", "-bob")]
    server_ip, alice_ip, bob_ip = ["10.241.0." + str(i) for i in (1, 2, 3)]

    def emit(**fields):
        print(json.dumps(fields), flush=True)

    def nic(node, ip):
        rows = json.loads(inside(node, "ip", "-j", "-4", "addr"))
        return next(
            (row["ifname"], entry["prefixlen"])
            for row in rows
            for entry in row["addr_info"]
            if entry["local"] == ip
        )

    def probe(node, dst, count):
        out = inside(
            node, "ping", "-n", "-c", str(count), "-i", "0.025", "-W", "1", dst
        )
        replies = [int(x) for x in re.findall(r"seq=(\d+)\s+ttl=", out)]
        assert len(replies) == len(set(replies)), out
        missing = sorted(set(range(count)) - set(replies))
        return {"sent": count, "received": len(replies), "missing": missing}

    def sample(target, count, duration):
        inside(server, "rm", "-f", "/tmp/capture.ready")
        with ThreadPoolExecutor(1) as pool:
            result = pool.submit(inside, server, "python3", "/tmp/capture.py",
                                 str(duration), *(["--mixed"] if mixed else []))
            wait_for(
                lambda: inside(
                    server, "sh", "-c", "test -e /tmp/capture.ready && echo ok"
                ),
                "capture",
            )
            assert probe(server, target, count)["received"] == count
            return json.loads(result.result())

    def capture(target, expected, wait_for_paths=False):
        marker = "e2" if target == alice_ip else "00"
        def uplink_counts(count):
            return {f"{ip}/{marker}": count for ip in expected}

        if mixed and wait_for_paths:
            # WireGuard can already exchange native packets while the new
            # server answers Alice's first (or retried) registration.
            wait_for(lambda: sample(target, 3, 0.6)["up"] == uplink_counts(3),
                     "negotiation on all reachable uplinks")
        destinations = sample(target, 24, 1.5)
        if mixed:
            uplinks = destinations["up"]
            assert uplinks == uplink_counts(24), uplinks
            emit(test="uplink copies and framing", inner=target, outer=uplinks)
            destinations = destinations["down"]
        assert set(destinations) == set(expected), (destinations, expected)
        assert all(n == 24 for n in destinations.values()), destinations
        emit(test="downlink destinations", inner=target, outer=destinations)

    policy = {}

    def set_route(node, dev):
        if shared:
            gateway, table = policy[node, dev]
            inside(
                node,
                "ip",
                "route",
                "replace",
                virtual_server + "/32",
                "via",
                gateway,
                "dev",
                dev,
                "onlink",
                "table",
                table,
            )

            if auto and table != "main":
                # Keep the second WAN reachable in the normal FIB as well.
                # Linux loose reverse-path filtering checks that table for
                # inbound replies even when outbound sockets use an oif rule.
                inside(node, "ip", "route", "replace", virtual_server + "/32",
                       "via", gateway, "dev", dev, "onlink", "metric", "200")

    def move(node, dev, old, new, prefix):
        inside(node, "ip", "addr", "del", f"{old}/{prefix}", "dev", dev)
        inside(node, "ip", "addr", "add", f"{new}/{prefix}", "dev", dev)
        set_route(node, dev)
        # Discard ARP state for an address explicitly reassigned between clients.
        inside(
            gw_a if shared and node == bob else server,
            "ip",
            "neigh",
            "flush",
            "to",
            new,
        )

    def moving(action, title):
        with ThreadPoolExecutor(2) as pool:
            live = [pool.submit(probe, peer, server_ip, 140) for peer in (alice, bob)]
            time.sleep(0.8)
            action()
            results = [job.result() for job in live]
        for r in results:
            assert r["received"] > 0 and not set(r["missing"]) & set(range(100, 140)), r
        emit(test=title, alice=results[0], bob=results[1])

    with ExitStack() as clean:
        for network in (a, b, shared_net) if shared else (a, b):
            docker("network", "create", "--internal", network)
            clean.callback(docker, "network", "rm", network)
        gw_a, gw_b = name + "-router-a", name + "-router-b"
        if shared:
            for gw, net in ((gw_a, a), (gw_b, b)):
                docker(
                    "run",
                    "-d",
                    "--name",
                    gw,
                    "--network",
                    net,
                    "--cap-add=NET_ADMIN",
                    "--sysctl",
                    "net.ipv4.ip_forward=1",
                    image,
                    "sleep",
                    "infinity",
                )
                clean.callback(docker, "rm", "-f", gw)
                docker("network", "connect", shared_net, gw)
        for node in (server, alice, bob):
            docker(
                "run",
                "-d",
                "--name",
                node,
                "--network",
                shared_net if shared and node == server else a,
                "--cap-add=NET_ADMIN",
                "--device=/dev/net/tun",
                image,
                "sleep",
                "infinity",
            )
            clean.callback(docker, "rm", "-f", node)
            if node == alice or (node == server and not shared):
                docker("network", "connect", b, node)
        docker(
            "cp",
            str(Path(__file__).with_name("capture.py")),
            server + ":/tmp/capture.py",
        )
        paths = [] if shared else [address(server, n) + ":51820" for n in (a, b)]
        a1, a2, b1 = address(alice, a), address(alice, b), address(bob, a)
        new_a1 = a1.rsplit(".", 1)[0] + ".101"
        new_a2 = a2.rsplit(".", 1)[0] + ".102"
        ifa, pa = nic(alice, a1)
        ifb, pb = nic(alice, a2)
        ifbob, p_bob = nic(bob, b1)
        if shared:
            virtual_server = address(server, shared_net)
            policy[alice, ifa] = (address(gw_a, a), "main")
            policy[alice, ifb] = (address(gw_b, b), "102")
            policy[bob, ifbob] = (address(gw_a, a), "main")
            for host, prefix, gateway in [(a1, pa, gw_a), (a2, pb, gw_b)]:
                subnet = str(ipaddress.ip_network(f"{host}/{prefix}", strict=False))
                inside(
                    server,
                    "ip",
                    "route",
                    "replace",
                    subnet,
                    "via",
                    address(gateway, shared_net),
                )
            for node, dev in policy:
                set_route(node, dev)
            inside(
                alice,
                "ip",
                "rule",
                "add",
                "pref",
                "102",
                *(("oif", ifb) if auto else ("ipproto", "udp", "sport", "51821")),
                "table",
                "102",
            )
            paths = [virtual_server + ":51820"]
            if not auto:
                paths.append(virtual_server + ":51820@51821")
        sk = managed_device(INTEGRATED, server, server_ip) if managed else configure(server, "bind", server_ip)
        if mixed:
            # Provision both peer keys in the same profile before the real run.
            inside(server, "wg-engarde", "down", "/tmp/wg0.conf")
        for node, ip, destinations in [
            (alice, alice_ip, paths),
            (bob, bob_ip, paths[:1]),
        ]:
            stock = mixed and node == bob
            if managed and not stock:
                key = managed_device(INTEGRATED, node, ip, sk, destinations, server_ip)
            else:
                key = configure(node, "pure" if stock else "bind", ip, destinations)
                inside(
                    node,
                    "wg",
                    "set",
                    "wg0",
                    "peer",
                    sk,
                    "allowed-ips",
                    server_ip + "/32",
                    "endpoint",
                    paths[0],
                )
            if mixed:
                inside(server, "sh", "-ec",
                       'printf "\n[Peer]\nPublicKey = %s\nAllowedIPs = %s/32\n" "$1" "$2" >>/tmp/wg0.conf; '
                       'if [ -n "$3" ]; then printf "Endpoint = %s\n" "$3" >>/tmp/wg0.conf; fi',
                       "sh", key, ip, b1 + ":51820" if stock else "")
            else:
                inside(server, "wg", "set", "wg0", "peer", key, "allowed-ips", ip + "/32")
        if mixed:
            inside(server, "wg-engarde", "up", "/tmp/wg0.conf")
            inside(server, "sh", "-ec", "pidof wg-engarde >/tmp/wg.pid")
        for node in (alice, bob):
            wait_for(
                lambda node=node: probe(node, server_ip, 1)["received"],
                "first handshake",
            )
        before = inside(server, "wg", "show", "wg0", "latest-handshakes")
        pid_command = ("sh", "-ec", 'pid=$(cat /tmp/wg.pid); kill -0 "$pid"; echo "$pid"')
        pids = [inside(n, *pid_command) for n in (server, alice, bob)]
        capture(alice_ip, [a1, a2], wait_for_paths=True)
        capture(bob_ip, [b1])
        moving(
            lambda: move(alice, ifa, a1, new_a1, pa),
            "Alice changes primary IP with second line up",
        )
        capture(alice_ip, [new_a1, a2])
        # Bob takes the primary IP vacated by Alice. Foreground clients also reuse its UDP port.
        moving(
            lambda: move(bob, ifbob, b1, a1, p_bob),
            "Bob takes Alice's previous IP on his only line",
        )
        capture(bob_ip, [a1])
        capture(alice_ip, [new_a1, a2])
        # This time the roaming client temporarily has no working alternate route.
        inside(alice, "ip", "link", "set", ifa, "down")
        moving(
            lambda: move(alice, ifb, a2, new_a2, pb),
            "Alice changes secondary IP with primary down",
        )
        capture(bob_ip, [a1])
        # Server can still attempt the unavailable primary until its lease expires.
        time.sleep(13)
        capture(alice_ip, [new_a2])
        inside(alice, "ip", "link", "set", ifa, "up")
        set_route(alice, ifa)
        wait_for(
            lambda: inside(
                alice,
                "ping",
                "-I",
                ifa,
                "-c",
                "1",
                "-W",
                "1",
                address(gw_a if shared else server, a),
            ),
            "primary route",
        )
        time.sleep(2)
        capture(alice_ip, [new_a1, new_a2])
        capture(bob_ip, [a1])
        assert sorted(before.splitlines()) == sorted(
            inside(server, "wg", "show", "wg0", "latest-handshakes").splitlines()
        )
        assert pids == [inside(n, *pid_command) for n in (server, alice, bob)]
        emit(
            test="unchanged WireGuard handshake timestamps and running processes",
            peers=2,
        )


if __name__ == "__main__":
    main()
