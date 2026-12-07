# Engarde v2

Engarde keeps a WireGuard tunnel connected over multiple uplinks. It was built for live radio, where a lost audio packet matters more than the bandwidth used to send a second copy. When both ends run Engarde, each validated path carries a copy and WireGuard accepts the first one that arrives. A standard WireGuard peer can use the same managed server and receives a single copy.

**v2 is in development and is the recommended starting point for new installations.** Existing v1 deployments use the [master branch](https://github.com/porech/engarde/tree/master). The planned transition will make v2 the default branch under the name `main` and preserve today's `master` as `v1`.

## Getting started

1. Download a development build from [Build Engarde runs for v2](https://github.com/porech/engarde/actions/workflows/build.yml?query=branch%3Av2). Sign in to GitHub, open a successful run, and download the artifact for your operating system. Extract the archive for your CPU inside it. Each artifact includes SHA-256 checksums. Alternatively, [build from source](BUILDING.md).
2. Prepare a normal WireGuard profile, such as `office.conf`. List each peer once in a `[Peer]` section with its public key, allowed IPs and optional endpoint. On the listening host, set `ListenPort` and allow or forward that UDP port. For redundancy, run Engarde on both hosts and give each client uplink a working route to its peer.
3. Install the [dependencies for your platform](experiments/wg-bind/README.md#managed-profiles). On Linux or macOS, with the binary on PATH, run:

```sh
sudo wg-engarde up /etc/wireguard/office.conf
sudo wg-engarde status /etc/wireguard/office.conf
sudo wg-engarde down /etc/wireguard/office.conf
```

The managed device uses wireguard-go. It creates the virtual interface, applies the profile and discovers uplinks as interfaces appear, disappear or change address. Windows uses a service and requires the matching Wintun DLL. On OpenWrt, use the Linux build for the router architecture and configure the firewall zone and forwarding. The managed profile currently starts from the CLI.

### Monitoring and uplink selection

For a client, an optional `office.yml` alongside `office.conf` can label or exclude interfaces and enable the embedded web manager. The following example makes the dashboard available on the local host at port 9001:

```yaml
client:
  interfaceLabels: {eth0: Fiber, wwan0: LTE}
  webManager:
    listenAddr: "127.0.0.1:9001"
```

Use `server.webManager` on a passive server. The dashboard shows validated paths, local TX and RX counts, additional copies and the observed replication factor. With four healthy paths, 20 datagrams can produce 60 additional copies. During a failure, a path can remain registered until its lease expires. The [managed profile guide](experiments/wg-bind/README.md) covers exclusions, per-interface destinations, fixed paths, authentication and mixed WireGuard/Engarde peers.

## Relay mode and migration from v1

Keep an externally managed WireGuard interface by running `engarde-client` and `engarde-server` with their YAML configuration. Upgrade the Engarde programs at both ends together. The v2 control protocol is incompatible with v1. A v2 relay server can serve multiple clients on one UDP port; WireGuard continues to authenticate each peer. [Relay setup and examples](docs/relay.md) · [Sample YAML](engarde.yml.sample) · [Wire protocol](docs/protocol-v2.md)

To move from a relay to a managed tunnel, use your WireGuard profile and change the remote `Endpoint` from the local relay to the public Engarde address. Existing Engarde YAML can also supply the remote address during migration. Stop the old tunnel and relay before starting a managed profile that owns the same interface or port.

## Development

[Build and test instructions](BUILDING.md) · [Relay network resilience tests](tests/network/README.md) · [Managed network tests and benchmarks](experiments/wg-bind/README.md)

Engarde is distributed under the [GNU GPL v2](LICENSE.txt). The logo is based on the Go gopher designed by Renée French and licensed under [Creative Commons Attribution 3.0](https://creativecommons.org/licenses/by/3.0/).
