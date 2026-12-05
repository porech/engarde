"""Run from any directory with Python 3, Go, and a Linux Docker engine."""

import argparse
import json
import os
import subprocess
import tempfile
import threading
import time
import uuid
from concurrent.futures import ThreadPoolExecutor
from contextlib import ExitStack
from itertools import count as counter
from pathlib import Path

HERE = Path(__file__).resolve().parent
REPO = HERE.parents[1]
IMAGE = "engarde-v2-nettest-local"
run_numbers = counter(1)
output_lock = threading.Lock()


def command(*args, **kwargs):
    return subprocess.check_output(args, text=True, **kwargs).strip()


def docker(*args, **kwargs):
    return command("docker", *args, **kwargs)


def inside(node, *args, **kwargs):
    return docker("exec", node, *args, **kwargs)


def address(node, network):
    networks = json.loads(docker("inspect", "-f", "{{json .NetworkSettings.Networks}}", node))
    return networks[network]["IPAddress"]


def interface(node, ip):
    for dev in json.loads(inside(node, "ip", "-j", "-4", "addr")):
        if any(a["local"] == ip for a in dev["addr_info"]):
            return dev["ifname"]
    raise AssertionError(f"{ip} inaccessible on {node}")


def install(node, text, dest):
    docker("exec", "-i", node, "sh", "-ec", 'cat > "$1"', "sh", dest, input=text)


def launch(node, role, config):
    install(node, json.dumps({role: config}), "/tmp/" + role + ".json")
    docker(
        "exec",
        "-d",
        node,
        "sh",
        "-ec",
        'echo $$ > /tmp/"$1".pid; exec /bin-test/"$1" /tmp/"$1".json >>/tmp/"$1".log 2>&1',
        "sh",
        role,
    )


def stop(node, role):
    inside(
        node,
        "sh",
        "-ec",
        'pid=$(cat /tmp/"$1".pid); kill "$pid"; while [ -e /proc/"$pid"/exe ]; do sleep 0.02; done',
        "sh",
        role,
        timeout=5,
    )


def wg(node, ip):
    inside(node, "sh", "-ec", "umask 077; wg genkey > /tmp/wg.key")
    inside(node, "ip", "link", "add", "wg0", "type", "wireguard")
    inside(node, "wg", "set", "wg0", "listen-port", "51820", "private-key", "/tmp/wg.key")
    inside(node, "ip", "address", "add", ip + "/24", "dev", "wg0")
    inside(node, "ip", "link", "set", "wg0", "mtu", "1420", "up")
    return inside(node, "wg", "show", "wg0", "public-key")


def api(node):
    return json.loads(inside(node, "wget", "-qO-", "http://127.0.0.1:19001/api/v1/get-list"))


def wait_for(check, description, timeout=12):
    start = time.monotonic()
    while time.monotonic() - start < timeout:
        try:
            if check():
                return time.monotonic() - start
        except subprocess.CalledProcessError:
            pass
        time.sleep(0.1)
    raise AssertionError("timed out waiting for " + description)


def loss(node, dev, *args):
    inside(node, "tc", "qdisc", "replace", "dev", dev, "root", "netem", *args)


def clear(node, dev):
    inside(node, "tc", "qdisc", "del", "dev", dev, "root")


def traffic(label, a, b, count=200, rate=100, minimum=1, pause=0.15, change=None, at_ns=0):
    """Send independent numbered streams both ways and validate decrypted results."""
    run = next(run_numbers)
    with ThreadPoolExecutor(max_workers=2) as pool:
        jobs = [
            pool.submit(
                inside,
                src[0],
                "python3",
                "/suite/traffic.py",
                "send",
                dst[1],
                str(run),
                str(count),
                str(rate),
                str(at_ns),
            )
            for src, dst in ((a, b), (b, a))
        ]
        if change:
            change()
        starts = [int(job.result(timeout=count / rate + 15)) for job in jobs]
    time.sleep(pause)
    results = []
    delays = []
    for start, (src, dst) in zip(starts, ((a, b), (b, a))):
        rows = inside(dst[0], "awk", f"$1 == {run}", "/tmp/received").splitlines()
        delays.append(f"{(int(rows[0].split()[2]) - start) / 1e9:.3f}s" if rows else "none")
        seqs = set()
        for row in rows:
            _, seq, _, sender, valid = row.split()
            seq = int(seq)
            assert sender == src[1] and valid == "1" and 0 <= seq < count and seq not in seqs, row
            seqs.add(seq)
        results.append(len(seqs))
    with output_lock:
        print(
            f"{label}: {results[0]}/{count} up, {results[1]}/{count} down; first arrival {delays[0]} / {delays[1]}",
            flush=True,
        )
    assert min(results) >= count * minimum, (label, results, count * minimum)
    return results


def synchronized_traffic(label, via, direct, destination, minimum):
    # All containers use the same Linux monotonic clock. Let all four senders
    # start before the common deadline to remove docker-exec launch skew.
    now = int(inside(destination[0], "python3", "-c", "import time; print(time.monotonic_ns())"))
    with ThreadPoolExecutor(max_workers=2) as pool:
        jobs = [
            pool.submit(
                traffic,
                f"{label}, {route}",
                peer,
                destination,
                count=1200,
                minimum=minimum,
                at_ns=now + 1_000_000_000,
            )
            for route, peer in (("Engarde", via), ("direct WireGuard", direct))
        ]
        return [job.result() for job in jobs]


def mapping(node, ip, cleanup):
    process = subprocess.Popen(
        ["docker", "exec", "-i", node, "python3", "/suite/mapping.py", ip],
        stdin=subprocess.PIPE,
        stdout=subprocess.PIPE,
        text=True,
    )

    def close():
        process.stdin.close()
        process.wait(timeout=10)
        process.stdout.close()

    cleanup.callback(close)
    assert process.stdout.readline().strip() == "ready"

    def control(**fields):
        print(json.dumps(fields), file=process.stdin, flush=True)
        return json.loads(process.stdout.readline())

    return control


def restart_behind_nat(first, server_peer, client_peer, config, translate, active, lease):
    previous = translate()["outside"]
    stop(first, "client")
    started = time.monotonic()
    launch(first, "client", config)
    wait_for(lambda: active(first) == 1, "client restarted behind the same NAT mapping", lease + 12)
    elapsed = time.monotonic() - started
    assert translate()["outside"] == previous
    print(f"restart behind unchanged NAT endpoint: {elapsed:.2f}s to validate", flush=True)
    inside(first, "ping", "-c", "1", "-W", "4", server_peer[1])
    traffic("same NAT tuple after process restart", client_peer, server_peer)
    return elapsed


def suite(cleanup, bins, soak, lease, case):
    prefix = "engarde-check-" + uuid.uuid4().hex[:8]
    nets = [prefix + "-a", prefix + "-b"]
    for net in nets:
        docker("network", "create", "--internal", net)
        cleanup.callback(docker, "network", "rm", net)
    clients = [prefix + "-one", prefix + "-two"]
    server = prefix + "-server"
    for node in [server, *clients]:
        docker(
            "run",
            "-d",
            "--name",
            node,
            "--network",
            nets[0],
            "--cap-add=NET_ADMIN",
            IMAGE,
            "sleep",
            "infinity",
        )
        cleanup.callback(docker, "rm", "-f", node)
        docker("cp", str(bins), node + ":/bin-test")
        inside(node, "mkdir", "/suite")
        for script in ("traffic.py", "mapping.py"):
            docker("cp", str(HERE / script), node + ":/suite/" + script)

    def diagnostics(error, _value, _traceback):
        if error is None:
            return
        for node in [server, *clients]:
            for args in (
                ("wg", "show", "wg0", "endpoints"),
                ("wg", "show", "wg0", "latest-handshakes"),
                ("ss", "-H", "-4", "-uan"),
            ):
                print(node, *args, flush=True)
                subprocess.run(["docker", "exec", node, *args], check=False)

    cleanup.push(diagnostics)
    first, second = clients
    for node in (server, first):
        docker("network", "connect", nets[1], node)
    ips = {
        node: [address(node, net) for net in nets[: 1 if node == second else 2]]
        for node in [server, *clients]
    }
    dev = {node: [interface(node, ip) for ip in ips[node]] for node in ips}
    s, a, b = (server, "10.241.0.1"), (first, "10.241.0.2"), (second, "10.241.0.3")
    skey = wg(*s)
    for client in (a, b):
        key = wg(*client)
        inside(server, "wg", "set", "wg0", "peer", key, "allowed-ips", client[1] + "/32")
        inside(
            client[0],
            "wg",
            "set",
            "wg0",
            "peer",
            skey,
            "allowed-ips",
            s[1] + "/32",
            "endpoint",
            "127.0.0.1:59401",
        )
    for node, ip in (s, a, b):
        docker("exec", "-d", node, "python3", "/suite/traffic.py", "receive", ip)
    manager = {"listenAddr": "127.0.0.1:19001"}
    server_cfg = {
        "listenAddr": "0.0.0.0:59501",
        "dstAddr": "127.0.0.1:51820",
        "clientTimeout": lease,
        "webManager": manager,
    }
    base_cfg = {
        "listenAddr": "127.0.0.1:59401",
        "dstAddr": ips[server][0] + ":59501",
        "excludedInterfaces": ["wg0", "lo"],
        "webManager": manager,
    }
    a_cfg = dict(base_cfg, dstOverrides=[{"ifName": dev[first][1], "dstAddr": ips[server][1] + ":59501"}])
    # Clients start offline and must retry without a WireGuard handshake.
    launch(first, "client", a_cfg)
    launch(second, "client", base_cfg)
    time.sleep(1.2)
    launch(server, "server", server_cfg)

    def active(node):
        return sum(i["status"] == "active" for i in api(node)["interfaces"])

    wait_for(lambda: active(first) == 2 and active(second) == 1, "all three paths")
    if case == "nat-restart":
        translate = mapping(server, ips[server][0], cleanup)
        stop(first, "client")
        one = dict(
            base_cfg, dstAddr=ips[server][0] + ":59502", excludedInterfaces=["wg0", "lo", dev[first][1]]
        )
        launch(first, "client", one)
        wait_for(lambda: active(first) == 1, "initial path through NAT")
        inside(first, "ping", "-c", "1", "-W", "4", s[1])
        elapsed = restart_behind_nat(first, s, a, one, translate, active, lease)
        assert elapsed < 5, "old path lease delayed client restart"
        return
    inside(first, "ping", "-c", "1", "-W", "3", s[1])
    inside(second, "ping", "-c", "1", "-W", "3", s[1])
    if case == "simultaneous":
        for node in (first, second, server):
            for d in dev[node]:
                loss(node, d, "delay", "80ms")

        # Give both sides known endpoints but fresh WG session state. One
        # comparison peer talks directly to the kernel backend, bypassing Engarde.
        def fresh_sessions():
            endpoints = dict(
                line.split() for line in inside(server, "wg", "show", "wg0", "endpoints").splitlines()
            )
            for node, ip in (a, b):
                key = inside(node, "wg", "show", "wg0", "public-key")
                remote = "127.0.0.1:59401" if node == first else ips[server][0] + ":51820"
                reverse = endpoints[key] if node == first else ips[second][0] + ":51820"
                inside(node, "wg", "set", "wg0", "peer", skey, "remove")
                inside(server, "wg", "set", "wg0", "peer", key, "remove")
                inside(
                    node, "wg", "set", "wg0", "peer", skey, "endpoint", remote, "allowed-ips", s[1] + "/32"
                )
                inside(
                    server, "wg", "set", "wg0", "peer", key, "endpoint", reverse, "allowed-ips", ip + "/32"
                )

        fresh_sessions()
        via, direct = synchronized_traffic("simultaneous init", a, b, s, minimum=0)
        print(f"direct control comparison: Engarde {via}, direct {direct}", flush=True)
        assert not (min(direct) == 1200 and min(via) == 0), "stall only through Engarde"
        fresh_sessions()
        for peer in (a, b):
            inside(peer[0], "ping", "-c", "1", "-W", "4", s[1])
            traffic("one-sided initiation, " + peer[1], peer, s)
        return
    if case in ("cold", "keepalive"):
        # Identical kernel, peer settings and application probes. Route B
        # directly so Engarde and plain WireGuard see the same idle interval.
        second_key = inside(second, "wg", "show", "wg0", "public-key")
        inside(second, "wg", "set", "wg0", "peer", skey, "endpoint", ips[server][0] + ":51820")
        inside(server, "wg", "set", "wg0", "peer", second_key, "endpoint", ips[second][0] + ":51820")
        inside(second, "ping", "-c", "1", "-W", "3", s[1])
        if case == "keepalive":
            for node in (first, second, server):
                for d in dev[node]:
                    loss(node, d, "delay", "80ms")
            for node in (first, second):
                inside(node, "wg", "set", "wg0", "peer", skey, "persistent-keepalive", "25")
            print("190s application idle, WG PersistentKeepalive=25 on clients", flush=True)
            time.sleep(190)
            for node in (first, second):
                last = int(inside(node, "wg", "show", "wg0", "latest-handshakes").split()[1])
                assert 0 <= int(inside(node, "date", "+%s")) - last < 180
            synchronized_traffic("synchronized traffic after idle with keepalive", a, b, s, minimum=1)
            return
        print("letting both kernel WireGuard sessions idle for 190s", flush=True)
        time.sleep(190)
        for node in (first, second):
            stamp = int(inside(node, "wg", "show", "wg0", "latest-handshakes").split()[1])
            assert int(inside(node, "date", "+%s")) - stamp >= 180
        for node in (first, second):
            start = time.monotonic()
            inside(node, "ping", "-c", "1", "-W", "5", s[1])
            print(f"{node}: first round trip after idle {time.monotonic() - start:.3f}s", flush=True)
        with ThreadPoolExecutor(max_workers=2) as pool:
            jobs = [
                pool.submit(traffic, label, peer, s, 1200, 100)
                for label, peer in (("cold peer via Engarde", a), ("cold peer via direct WireGuard", b))
            ]
            for job in jobs:
                job.result()
        traffic("warm again, through Engarde", a, s)
        return
    if case == "flaps":
        before = int(inside(first, "wg", "show", "wg0", "latest-handshakes").split()[1])

        def alternate_failures():
            stop_at = time.monotonic() + soak
            cycles = 0
            while time.monotonic() + lease + 6 < stop_at:
                idx = cycles % 2
                for node in (first, server):
                    loss(node, dev[node][idx], "loss", "100%")
                wait_for(lambda: active(first) == 1, "failed path expiry", lease + 4)
                for node in (first, server):
                    clear(node, dev[node][idx])
                wait_for(lambda: active(first) == 2, "path revalidated", 12)
                cycles += 1
            assert cycles >= 2
            print(f"{cycles} alternating outages through lease expiry", flush=True)

        traffic(
            "continuous stream through alternating link outages",
            a,
            s,
            count=soak * 200,
            rate=200,
            change=alternate_failures,
        )
        if soak >= 145:
            assert int(inside(first, "wg", "show", "wg0", "latest-handshakes").split()[1]) > before
            print("WireGuard rekey during alternating failover verified", flush=True)
        return
    with ThreadPoolExecutor(max_workers=2) as pool:
        flows = [
            pool.submit(traffic, label, peer, s, 1200, 400)
            for label, peer in (
                ("two healthy paths, simultaneous clients", a),
                ("second simultaneous client", b),
            )
        ]
        for flow in flows:
            flow.result()
    for node in (first, server):
        for d in dev[node]:
            loss(node, d, "delay", "20ms", "10ms", "duplicate", "30%", "reorder", "50%")
    traffic("duplication and reordering without drops", a, s, pause=0.5)
    for node in (first, server):
        for d in dev[node]:
            clear(node, d)

    # Force a delayed initial validation on the only usable link.
    def toggle(node, action, name):
        reply = inside(
            node,
            "wget",
            "-qO-",
            "--post-data",
            json.dumps({"interface": name}),
            "http://127.0.0.1:19001/api/v1/" + action,
        )
        assert json.loads(reply)["status"] == "ok"

    # The dashboard immediately reflects the desired exclusion. Wait until the
    # discovery loop has actually closed both bound UDP sockets.
    def bound_uplinks():
        sockets = inside(first, "ss", "-H", "-4", "-l", "-u", "-n")
        return [
            line
            for line in sockets.splitlines()
            if line.split()[3].rsplit(":", 1)[0].split("%")[0] in ips[first]
        ]

    assert len(bound_uplinks()) == 2
    for d in dev[first]:
        toggle(first, "exclude", d)
    wait_for(lambda: not bound_uplinks(), "both uplink sockets closed")
    for node in (first, server):
        loss(node, dev[node][0], "delay", "550ms")
    started = time.monotonic()
    toggle(first, "include", dev[first][0])
    wait_for(lambda: active(first) == 1, "validation over 1.1s RTT", 15)
    elapsed = time.monotonic() - started
    assert elapsed >= 2.0, "registered before two delayed round trips"
    print(f"sole high-latency path validated in {elapsed:.2f}s including interface discovery", flush=True)
    traffic("1.1s outer RTT", a, s, count=150, minimum=1, pause=1.2)
    for node in (first, server):
        clear(node, dev[node][0])
    toggle(first, "include", dev[first][1])
    wait_for(lambda: active(first) == 2, "both interfaces back")

    def unplug():
        time.sleep(0.4)
        inside(first, "ip", "link", "set", dev[first][0], "down")

    traffic("link goes down during stream", a, s, count=400, change=unplug)
    inside(first, "ip", "link", "set", dev[first][0], "up")
    wait_for(lambda: active(first) == 2, "reconnected link")
    for node, idx in ((first, 0), (server, 1)):
        loss(node, dev[node][idx], "loss", "100%")
    traffic("opposite one-way blackholes", a, s)
    for node, idx in ((first, 0), (server, 1)):
        clear(node, dev[node][idx])
    for node in (first, server):
        for d in dev[node]:
            loss(node, d, "delay", "45ms", "20ms", "loss", "30%", "duplicate", "12%", "reorder", "35%")
    traffic(
        "both paths loss/jitter/duplication/reordering", a, s, count=600, rate=100, minimum=0.45, pause=0.6
    )
    for node in (first, server):
        for d in dev[node]:
            clear(node, d)
    wait_for(lambda: active(first) == 2, "renewal after loss")
    tcp = subprocess.Popen(
        ["docker", "exec", first, "python3", "/suite/traffic.py", "tcp", s[1], str(lease + 10)],
        stdout=subprocess.PIPE,
        text=True,
    )
    wait_for(
        lambda: "ESTAB" in inside(first, "ss", "-nt", "dst", s[1] + ":30001"), "TCP connection established"
    )
    for d in dev[first]:
        loss(first, d, "loss", "100%")
    for d in dev[server]:
        loss(server, d, "loss", "100%")
    wait_for(
        lambda: not api(server)["sockets"] and active(first) == 0,
        "leases expire in total outage",
        lease + 8,
    )
    assert traffic("complete outage", a, s, count=50, minimum=0) == [0, 0]
    for node in (first, server):
        for d in dev[node]:
            clear(node, d)
    started = time.monotonic()
    wait_for(lambda: active(first) == 2, "paths after complete outage")
    # Seed WireGuard roaming to its newly allocated backend endpoint.
    inside(first, "ping", "-c", "1", "-W", "4", s[1])
    print(f"post-outage bidirectional reachability: {time.monotonic() - started:.2f}s", flush=True)
    traffic("both links restored", a, s)
    print(tcp.communicate(timeout=lease + 25)[0].strip(), flush=True)
    assert tcp.returncode == 0
    # Detach and reattach a real interface with a different address.
    docker("network", "disconnect", nets[1], first)
    wait_for(lambda: active(first) == 1, "interface disappeared")
    traffic("removed interface", a, s)
    # Reserve the released address so Docker assigns a new one on reconnection.
    holder = prefix + "-holder"
    docker("run", "-d", "--name", holder, "--network", nets[1], IMAGE, "sleep", "infinity")
    cleanup.callback(docker, "rm", "-f", holder)
    docker("network", "connect", nets[1], first)
    wait_for(lambda: active(first) == 2, "new interface with new IP")
    assert address(first, nets[1]) != ips[first][1]
    loss(first, dev[first][0], "loss", "100%")
    loss(server, dev[server][0], "loss", "100%")
    traffic("new IP is sole usable path", a, s)
    clear(first, dev[first][0])
    clear(server, dev[server][0])
    stop(server, "server")
    launch(server, "server", server_cfg)
    traffic("restart server mid-session", a, s, count=500, minimum=0.60)
    stop(first, "client")
    launch(first, "client", a_cfg)
    wait_for(lambda: active(first) == 2, "restarted client")
    # READY establishes Engarde reachability. The new process still has to
    # learn the local WG endpoint, and WG has to roam to the new backend socket.
    traffic("first packets after client restart", a, s, minimum=0.90)
    traffic("steady after client restart", a, s)
    inside(second, "ping", "-c", "1", "-W", "4", s[1])
    traffic("other client after restarts", b, s)
    # Make the WG backend temporarily unreachable while Engarde stays alive.
    inside(server, "wg", "set", "wg0", "listen-port", "51821")
    assert traffic("WireGuard backend unavailable", a, s, count=50, minimum=0) == [0, 0]
    inside(server, "wg", "set", "wg0", "listen-port", "51820")
    traffic("WireGuard backend back on its port", a, s)
    # One physical path with a translating middlebox and controlled signaling loss.
    translate = mapping(server, ips[server][0], cleanup)
    stop(first, "client")
    one = dict(base_cfg, dstAddr=ips[server][0] + ":59502", excludedInterfaces=["wg0", "lo", dev[first][1]])
    translate(drop={"1": 1, "2": 1, "3": 1, "4": 1})
    launch(first, "client", one)
    wait_for(lambda: active(first) == 1, "loss of each individual signaling message", 20)
    assert translate()["dropped"] == {"1": 1, "2": 1, "3": 1, "4": 1}
    inside(first, "ping", "-c", "1", "-W", "4", s[1])
    traffic("each control message lost once", a, s)
    last = translate()["outside"]
    for ip in (last[0], "127.20.0.2"):
        new = translate(ip=ip)["outside"]
        assert new != last
        traffic(f"NAT {'port' if last[0] == ip else 'IP and port'} changed", a, s, count=350, minimum=0.60)
        last = new
    elapsed = restart_behind_nat(first, s, a, one, translate, active, lease)
    assert elapsed < 5, "old path lease delayed client restart"
    # Loss and renewal rates during a longer run; both peers share one server.
    before = int(inside(first, "wg", "show", "wg0", "latest-handshakes").split()[1])
    traffic("steady-state soak", a, s, count=soak * 200, rate=200)
    since_handshake = int(inside(second, "date", "+%s")) - int(
        inside(second, "wg", "show", "wg0", "latest-handshakes").split()[1]
    )
    print(f"idle peer handshake age: {since_handshake}s", flush=True)
    # Measure idle resumption with a single initiator. The simultaneous
    # cold-start comparison is available independently with --case simultaneous.
    started = time.monotonic()
    inside(second, "ping", "-c", "1", "-W", "5", s[1])
    print(
        f"idle peer first round trip including WG resumption: {time.monotonic() - started:.3f}s", flush=True
    )
    traffic("second peer after soak", b, s)
    wait_for(lambda: len(api(server)["sockets"]) == 2, "obsolete NAT paths released", lease + 4)
    after = int(inside(first, "wg", "show", "wg0", "latest-handshakes").split()[1])
    if soak >= 145:
        assert after > before > 0, "missing WireGuard rekey during traffic"
        print(f"WireGuard rekey observed: last handshake advanced by {after - before}s", flush=True)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--soak", type=int, default=30, help="seconds of final bidirectional traffic")
    parser.add_argument("--lease", type=int, default=6, help="path lease in seconds")
    parser.add_argument(
        "--case",
        choices=("all", "nat-restart", "flaps", "cold", "simultaneous", "keepalive"),
        default="all",
    )
    args = parser.parse_args()
    if args.soak <= 0 or args.lease <= 0:
        parser.error("--soak and --lease must be positive")
    docker("build", "-t", IMAGE, "-", input=(HERE / "Dockerfile").read_text())
    arch = docker("image", "inspect", "-f", "{{.Architecture}}", IMAGE)
    with tempfile.TemporaryDirectory() as directory, ExitStack() as cleanup:
        for role in ("server", "client"):
            command(
                "go",
                "build",
                "-o",
                directory + "/" + role,
                "./cmd/engarde-" + role,
                cwd=REPO,
                env=dict(os.environ, GOOS="linux", GOARCH=arch, CGO_ENABLED="0"),
            )
        suite(cleanup, Path(directory), args.soak, args.lease, args.case)


if __name__ == "__main__":
    main()
