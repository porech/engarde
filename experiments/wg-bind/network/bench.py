"""Compare stock and integrated wireguard-go on fresh Linux network topologies."""

import json
import math
import os
import re
import statistics
import sys
import time
import uuid
from concurrent.futures import ThreadPoolExecutor
from contextlib import ExitStack
from pathlib import Path

from helpers import IMAGE, address, docker, inside, managed_device, wait_for

BIN = Path(os.environ["WG_GO_BIN"])
INTEGRATED = Path(os.environ["WG_ENGARDE_BIN"])


def configure(node, kind, ip, paths=()):
    binary = BIN if kind == "pure" else INTEGRATED
    docker("cp", str(binary), node + ":/tmp/wg")
    args = ["-f"] if kind == "pure" else (["-paths", ",".join(paths)] if paths else [])
    docker(
        "exec",
        "-d",
        node,
        "sh",
        "-ec",
        'echo $$ >/tmp/wg.pid; exec /tmp/wg "$@" wg0 >/tmp/wg.log 2>&1',
        "wg",
        *args,
    )
    wait_for(
        lambda: inside(
            node, "sh", "-c", "test -S /var/run/wireguard/wg0.sock && echo ready"
        ),
        "userspace UAPI",
    )
    details = json.loads(
        inside(node, "ip", "-details", "-j", "link", "show", "dev", "wg0")
    )[0]
    assert details["linkinfo"]["info_kind"] == "tun", details
    inside(node, "sh", "-ec",
           "umask 077; mkdir -p /etc/wireguard; wg genkey > /etc/wireguard/ephemeral.key")
    inside(
        node,
        "wg",
        "set",
        "wg0",
        "listen-port",
        "51820",
        "private-key",
        "/etc/wireguard/ephemeral.key",
    )
    inside(node, "ip", "addr", "add", ip + "/24", "dev", "wg0")
    inside(node, "ip", "link", "set", "wg0", "mtu", "1420", "up")
    return inside(node, "wg", "show", "wg0", "public-key")


def ping(node, count):
    data = inside(
        node,
        "ping",
        "-n",
        "-c",
        str(count),
        "-i",
        "0.025",
        "-W",
        "1",
        "10.241.0.1",
        timeout=10,
    )
    rtts = sorted(map(float, re.findall(r"time=([0-9.]+) ms", data)))
    return {
        "ping_count": count,
        "ping_received": len(rtts),
        "p50_ms": statistics.median(rtts),
        "p99_ms": rtts[math.ceil(0.99 * len(rtts)) - 1],
    }


def cpu(node):
    vals = list(map(int, inside(node, "head", "-1", "/proc/stat").split()[1:9]))
    return sum(vals), sum(vals) - vals[3] - vals[4]


def process_cpu(node):
    return float(
        inside(
            node,
            "python3",
            "-c",
            "import os; from pathlib import Path; pid=Path('/tmp/wg.pid').read_text().strip(); a=Path('/proc/'+pid+'/stat').read_text().split(); print((int(a[13])+int(a[14]))/os.sysconf('SC_CLK_TCK'))",
        )
    )


def wan(c, s, networks, emit):
    for node in (c, s):
        rows = json.loads(inside(node, "ip", "-4", "-j", "addr"))
        for index, network in enumerate(networks):
            ip = address(node, network)
            dev = next(
                row["ifname"]
                for row in rows
                if any(entry["local"] == ip for entry in row["addr_info"])
            )
            delay = "5ms" if index == 0 else "12ms"
            inside(
                node,
                "tc",
                "qdisc",
                "replace",
                "dev",
                dev,
                "root",
                "netem",
                "delay",
                delay,
                "2ms",
                "loss",
                "2%",
            )
        docker(
            "cp", str(Path(__file__).with_name("small_udp.py")), node + ":/tmp/echo.py"
        )
    docker("exec", "-d", s, "python3", "/tmp/echo.py", "server")
    wait_for(lambda: "4AF7" in inside(s, "cat", "/proc/net/udp"), "UDP echo listener")
    emit(
        test="wan",
        size=32,
        **json.loads(inside(c, "python3", "/tmp/echo.py", "client")),
    )


def trial(kind, rep, impaired=False, startup_only=False):
    net = "wggo-check-" + uuid.uuid4().hex[:8]
    c, s = net + "-c", net + "-s"

    def emit(**fields):
        print(json.dumps(dict(kind=kind, repeat=rep, **fields)), flush=True)

    with ExitStack() as clean:
        docker("network", "create", "--internal", net)
        clean.callback(docker, "network", "rm", net)
        second = net + "-2"
        if kind == "replica":
            docker("network", "create", "--internal", second)
            clean.callback(docker, "network", "rm", second)
        for node in (c, s):
            docker(
                "run",
                "-d",
                "--name",
                node,
                "--network",
                net,
                "--cap-add=NET_ADMIN",
                "--device=/dev/net/tun",
                IMAGE,
                "sleep",
                "infinity",
            )
            clean.callback(docker, "rm", "-f", node)
            if kind == "replica":
                docker("network", "connect", second, node)
        paths = [
            address(s, n) + ":51820"
            for n in ([net, second] if kind == "replica" else [net])
        ]
        if kind == "discovery":
            sk = managed_device(INTEGRATED, s, "10.241.0.1")
            ck = managed_device(INTEGRATED, c, "10.241.0.2", sk, paths, "10.241.0.1")
        else:
            sk = configure(s, kind, "10.241.0.1")
            ck = configure(c, kind, "10.241.0.2", paths)
        inside(s, "wg", "set", "wg0", "peer", ck, "allowed-ips", "10.241.0.2/32")
        inside(
            c,
            "wg",
            "set",
            "wg0",
            "peer",
            sk,
            "allowed-ips",
            "10.241.0.1/32",
            "endpoint",
            address(s, net) + ":51820",
        )
        try:
            startup_seconds = wait_for(
                lambda: inside(c, "ping", "-c", "1", "-W", "1", "10.241.0.1"),
                "tunnel traffic",
            )
        except AssertionError:
            for node in (c, s):
                for args in [
                    ("ip", "-br", "link"),
                    ("wg", "show", "wg0", "endpoints"),
                    ("wg", "show", "wg0", "transfer"),
                    ("cat", "/tmp/wg.log"),
                ]:
                    print(node, inside(node, *args), file=sys.stderr)
            raise
        for node in (c, s):
            assert (
                int(inside(node, "wg", "show", "wg0", "latest-handshakes").split()[-1])
                > 0
            )
        if startup_only:
            emit(test="startup", seconds=startup_seconds)
            return
        if impaired:
            wan(c, s, [net, second] if kind == "replica" else [net], emit)
            return
        inside(s, "iperf3", "-s", "-D", "-B", "10.241.0.1")
        emit(test="idle", **ping(c, 100))
        for proto, rate, size, way in [
            ("tcp", 0, 0, "up"),
            ("udp", 40, 128, "down"),
            ("udp", 10, 64, "up"),
            ("udp", 40, 128, "up"),
            ("udp", 180, 128, "up"),
        ]:

            def probe():
                time.sleep(0.45)
                return ping(c, 100)

            args = ["-u", "-b", f"{rate}M", "-l", str(size)] if proto == "udp" else []
            with ThreadPoolExecutor(max_workers=1) as pool:
                latency = pool.submit(probe)
                a = [process_cpu(n) for n in (c, s)]
                t0, b0 = cpu(c)
                data = json.loads(
                    inside(
                        c,
                        "iperf3",
                        "-c",
                        "10.241.0.1",
                        "-J",
                        "-t",
                        "4",
                        *args,
                        *(["-R"] if way == "down" else []),
                        timeout=15,
                    )
                )
                t1, b1 = cpu(c)
                b = [process_cpu(n) for n in (c, s)]
                if "error" in data:
                    raise RuntimeError(data["error"])
                rx = data["end"]["sum_received"]
                tx = data["end"]["sum_sent"]
                emit(
                    test=proto,
                    way=way,
                    size=size,
                    rate=rate,
                    rx_mbps=rx["bits_per_second"] / 1e6,
                    tx_mbps=tx["bits_per_second"] / 1e6,
                    loss_pct=rx.get("lost_percent"),
                    vm_core_pct=200 * (b1 - b0) / (t1 - t0),
                    wggo_core_pct=(sum(b) - sum(a)) * 25 if a else None,
                    **latency.result(),
                )


if __name__ == "__main__":
    if len(sys.argv) > 1:
        trial(
            sys.argv[1], int(sys.argv[2]), "--wan" in sys.argv, "--startup" in sys.argv
        )
    else:
        for rep, order in enumerate(
            [
                ("pure", "single", "replica"),
                ("single", "replica", "pure"),
                ("replica", "pure", "single"),
            ],
            1,
        ):
            for kind in order:
                trial(kind, rep)
