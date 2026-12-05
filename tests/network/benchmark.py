"""Measure Engarde process CPU and delivered UDP payload over kernel WireGuard."""

import argparse
import json
import uuid
from contextlib import ExitStack
from pathlib import Path

from run import HERE, IMAGE, address, docker, inside, interface, launch, wait_for, wg


def cpu_seconds(node, role):
    return float(
        inside(
            node,
            "python3",
            "-c",
            """
import os, sys
from pathlib import Path
pid = Path('/tmp/' + sys.argv[1] + '.pid').read_text().strip()
fields = Path('/proc/' + pid + '/stat').read_text().split()
print((int(fields[13]) + int(fields[14])) / os.sysconf('SC_CLK_TCK'))
""",
            role,
        )
    )


def packet_counts(node, devices, counter):
    files = [f"/sys/class/net/{dev}/statistics/{counter}_packets" for dev in devices]
    return [int(value) for value in inside(node, "cat", *files).split()]


def measure(client, server, devices, reverse, rate, seconds, payload_size=1200):
    counter = "rx" if reverse else "tx"
    before = packet_counts(client, devices, counter)
    start = [cpu_seconds(client, "client"), cpu_seconds(server, "server")]
    result = json.loads(
        inside(
            client,
            "iperf3",
            "-c",
            "10.241.0.1",
            "-u",
            "-J",
            "-b",
            f"{rate}M",
            "-l",
            str(payload_size),
            "-t",
            str(seconds),
            *(["-R"] if reverse else []),
        )
    )
    if "error" in result:
        raise RuntimeError(result["error"])
    received = result["end"]["sum_received"]
    sent = result["end"]["sum_sent"]
    used = [cpu_seconds(client, "client") - start[0], cpu_seconds(server, "server") - start[1]]
    after = packet_counts(client, devices, counter)
    # Each link should carry the stream. Allow drops under saturation.
    copies = [b - a for a, b in zip(before, after)]
    if min(copies) < sent["packets"] / 2:
        raise RuntimeError(f"physical path missing traffic: {copies}, sent {sent['packets']}")
    return {
        "direction": "down" if reverse else "up",
        "offered_mbps": rate,
        "sent_mbps": round(sent["bits_per_second"] / 1e6, 2),
        "received_mbps": round(received["bits_per_second"] / 1e6, 2),
        "lost_pct": round(received["lost_percent"], 3),
        "client_cpu_pct": round(100 * used[0] / seconds, 1),
        "server_cpu_pct": round(100 * used[1] / seconds, 1),
        "path_packets": copies,
    }


def benchmark(bins, paths, rates, seconds, payload_size=1200):
    prefix = "engarde-perf-" + uuid.uuid4().hex[:8]
    client, server = prefix + "-c", prefix + "-s"
    with ExitStack() as cleanup:
        nets = [prefix + str(i) for i in range(paths)]
        for net in nets:
            docker("network", "create", "--internal", net)
            cleanup.callback(docker, "network", "rm", net)
        for node in (client, server):
            docker(
                "run",
                "-d",
                "--name",
                node,
                "--cap-add=NET_ADMIN",
                "--network",
                nets[0],
                IMAGE,
                "sleep",
                "infinity",
            )
            cleanup.callback(docker, "rm", "-f", node)
            for net in nets[1:]:
                docker("network", "connect", net, node)
            docker("cp", str(bins.resolve()), node + ":/bin-test")
        ck, sk = wg(client, "10.241.0.2"), wg(server, "10.241.0.1")
        inside(server, "wg", "set", "wg0", "peer", ck, "allowed-ips", "10.241.0.2/32")
        inside(
            client,
            "wg",
            "set",
            "wg0",
            "peer",
            sk,
            "allowed-ips",
            "10.241.0.1/32",
            "endpoint",
            "127.0.0.1:59401",
        )
        devices = [interface(client, address(client, net)) for net in nets]
        destinations = [address(server, net) + ":59501" for net in nets]
        launch(server, "server", {"listenAddr": "0.0.0.0:59501", "dstAddr": "127.0.0.1:51820"})
        launch(
            client,
            "client",
            {
                "listenAddr": "127.0.0.1:59401",
                "dstAddr": destinations[0],
                "excludedInterfaces": ["wg0", "lo"],
                "dstOverrides": [{"ifName": dev, "dstAddr": dst} for dev, dst in zip(devices, destinations)],
            },
        )
        wait_for(
            lambda: inside(client, "ping", "-c", "1", "-W", "1", "10.241.0.1"),
            "WireGuard traffic",
            timeout=20,
        )
        inside(server, "iperf3", "-s", "-B", "10.241.0.1", "-D")
        for rate in rates:
            for reverse in (False, True):
                row = measure(client, server, devices, reverse, rate, seconds, payload_size)
                print(
                    json.dumps(
                        dict(build=bins.name, paths=paths, payload_bytes=payload_size, seconds=seconds, **row)
                    ),
                    flush=True,
                )


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "bins",
        type=Path,
        nargs="+",
        help="directories with Linux client and server binaries named client and server",
    )
    parser.add_argument("--paths", type=int, nargs="+", default=[1, 2])
    parser.add_argument("--rates", type=int, nargs="+", default=[100, 300])
    parser.add_argument("--payload", type=int, default=1200, help="UDP application payload size in bytes")
    parser.add_argument("--seconds", type=int, default=8)
    parser.add_argument("--repeat", type=int, default=3)
    args = parser.parse_args()
    if min(*args.paths, *args.rates, args.seconds, args.repeat) < 1:
        parser.error("all counts must be positive")
    if not 16 <= args.payload <= 1392:
        parser.error("--payload must fit a 16-byte iperf3 header and the 1420-byte tunnel MTU")
    docker("build", "-t", IMAGE, "-", input=(HERE / "Dockerfile").read_text())
    for i in range(args.repeat):
        for paths in args.paths:
            for bins in args.bins if i % 2 == 0 else reversed(args.bins):
                benchmark(bins, paths, args.rates, args.seconds, args.payload)


if __name__ == "__main__":
    main()
