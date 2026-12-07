"""Measure single-stream TCP goodput using one or two local Docker bridges."""

import argparse
import json
import sys
import uuid
from contextlib import ExitStack
from pathlib import Path

from run import IMAGE, address, docker, inside, install, interface, launch, wait_for, wg

sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "experiments/wg-bind/network"))
from helpers import managed_device


def trial(mode, paths, relay_dir, managed_bin, repeat):
    tag = "engarde-tcp-" + uuid.uuid4().hex[:8]
    client, server = tag + "-client", tag + "-server"
    networks = [tag + "-" + str(i) for i in range(paths)]
    client_ip, server_ip = "10.241.0.2", "10.241.0.1"
    with ExitStack() as clean:
        for network in networks:
            docker("network", "create", "--internal", network)
            clean.callback(docker, "network", "rm", network)
        for node in (server, client):
            docker("run", "-d", "--name", node, "--network", networks[0],
                   "--cap-add=NET_ADMIN", "--device=/dev/net/tun", IMAGE, "sleep", "infinity")
            clean.callback(docker, "rm", "-f", node)
            for network in networks[1:]:
                docker("network", "connect", network, node)

        devices = [interface(client, address(client, n)) for n in networks]
        servers = [address(server, n) for n in networks]
        port = 59501 if mode == "v1-relay" else 51820
        overrides = [dict(ifName=d, dstAddr=f"{s}:{port}") for d, s in zip(devices[1:], servers[1:])]
        endpoint = f"{servers[0]}:{port}"
        if mode == "v2-managed":
            if overrides:
                install(client, json.dumps({"client": {"dstOverrides": overrides}}), "/tmp/wg0.yml")
            sk = managed_device(managed_bin, server, server_ip)
            ck = managed_device(managed_bin, client, client_ip, sk, [endpoint], server_ip)
        else:
            sk, ck = wg(server, server_ip), wg(client, client_ip)
            if mode == "v1-relay":
                for node in (server, client):
                    docker("cp", str(relay_dir), node + ":/bin-test")
                launch(server, "server", dict(listenAddr="0.0.0.0:59501", dstAddr="127.0.0.1:51820"))
                launch(client, "client", dict(listenAddr="127.0.0.1:59401", dstAddr=endpoint,
                                              excludedInterfaces=["lo", "wg0"], dstOverrides=overrides))
                endpoint = "127.0.0.1:59401"
            inside(client, "wg", "set", "wg0", "peer", sk, "allowed-ips", server_ip + "/32",
                   "endpoint", endpoint)
        inside(server, "wg", "set", "wg0", "peer", ck, "allowed-ips", client_ip + "/32")
        wait_for(lambda: inside(client, "ping", "-c", "1", "-W", "1", server_ip), "tunnel")
        inside(server, "iperf3", "-s", "-B", server_ip, "-D")
        for reverse in (False, True):
            counter = "rx_bytes" if reverse else "tx_bytes"
            stats = [f"/sys/class/net/{d}/statistics/{counter}" for d in devices]
            before = list(map(int, inside(client, "cat", *stats).split()))
            result = json.loads(inside(client, "iperf3", "-c", server_ip, "-t", "5",
                                       "-O", "1", "-J", *(["-R"] if reverse else [])))
            if "error" in result:
                raise RuntimeError(result["error"])
            after = list(map(int, inside(client, "cat", *stats).split()))
            path_bytes = [a - b for a, b in zip(after, before)]
            if min(path_bytes) < 0.9 * max(path_bytes) or min(path_bytes) == 0:
                raise RuntimeError(f"unequal traffic on replicated paths: {path_bytes}")
            print(json.dumps(dict(mode=mode, paths=paths, repeat=repeat,
                                  direction="down" if reverse else "up", path_bytes=path_bytes,
                                  bps=result["end"]["sum_received"]["bits_per_second"])), flush=True)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("relay_dir", type=Path, help="directory with the v1 client and server binaries named client and server")
    parser.add_argument("managed_bin", type=Path, help="path to the v2 wg-engarde binary")
    args = parser.parse_args()
    modes = [("v1-relay", 1), ("v2-managed", 1), ("kernel", 1), ("v1-relay", 2), ("v2-managed", 2)]
    for i in range(3):
        for mode, paths in modes[i:] + modes[:i]:
            trial(mode, paths, args.relay_dir.resolve(), args.managed_bin.resolve(), i + 1)
