# Running Engarde as a UDP relay

Use the relay to keep a WireGuard device managed by the kernel, a router or another application. Install the v2 `engarde-client` and `engarde-server` executables at the respective ends. Existing v1 YAML settings can be reused. Coordinate the upgrade because v1 and v2 Engarde signaling are incompatible.

## Multiple uplinks to one server

Start with a working WireGuard tunnel. In this example WireGuard listens on UDP 59301 on the server. Expose UDP 59501 for Engarde and configure the client-side WireGuard peer's endpoint as `127.0.0.1:59401`.

```yaml
client:
  listenAddr: "127.0.0.1:59401"
  dstAddr: "198.51.100.32:59501"
  excludedInterfaces: [lo, wg0]

server:
  listenAddr: "0.0.0.0:59501"
  dstAddr: "127.0.0.1:59301"
```

Run `engarde-server engarde.yml` at the listening site and `engarde-client engarde.yml` at the remote site. Each program reads its own section. Exclude the WireGuard interface on the client so replicated traffic uses the physical uplinks. On Linux the client needs permission to bind its sockets to interfaces.

## Separate destination addresses

If each uplink reaches a different IP address on the server, set the primary in `client.dstAddr` and add a per-interface override:

```yaml
  dstOverrides:
    - ifName: eth1
      dstAddr: "192.168.2.2:59501"
```

A single relay server can group return paths for multiple v2 clients by their validated Engarde identities. WireGuard keys, allowed IPs and routing remain in the external WireGuard configuration. For standard WireGuard peers on the same public listener, use [managed mode](../README.md#getting-started).

The [sample YAML](../engarde.yml.sample) includes interface labels, write deadlines, lease duration and web manager options. The client dashboard supports live inclusion and exclusion of interfaces. Both dashboards report the copies sent and received on each validated path.
