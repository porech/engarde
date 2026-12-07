# Managed WireGuard profiles in Engarde v2

Each managed profile runs a wireguard-go device. The server configures all
WireGuard peers on that device through the standard UAPI. It learns Engarde return paths through v2 registration and native endpoints through WireGuard roaming. Each client generates one ephemeral
Ed25519 identity on startup and a random 16-byte identifier per uplink.
WireGuard's private keys stay in the device.

The fixed-path Bind uses the Go standard-network Bind. Discovered paths bind UDP sockets to each interface and source address. Linux reads batches directly into WireGuard buffers using epoll; macOS and Windows hand received datagrams to the WireGuard reader.
It sends the same encrypted batch once per validated path, without a relay
socket, an additional data header, a batching timer or a user-space data
queue. In foreground Engarde-only mode a single initial handshake can wait for the first path registration.
The Bind admits the first byte-identical handshake across the validated
paths of each group. A short per-group history prevents duplicate handshake
workers from processing the same exchange concurrently. WireGuard itself
authenticates transport data and rejects duplicate data packets. The sender writes to its paths
sequentially, so a blocked socket write can delay the next copy.

## Managed profiles

Build with `make integrated` at the repository root. The executable is written to
`dist/<os>/<arch>/wg-engarde` (with `.exe` on Windows). Use, for example,
`make integrated-linux-mipsle` for a little-endian MIPS router. The release
matrix uses Go 1.25.3, which also supports Windows on 32-bit ARM.

On each host use the usual platform WireGuard profile, named for the interface
(e.g. `office.conf`, up to 15 characters before the extension). The server can
have several peers with separate keys and AllowedIPs on one interface. Include
`ListenPort` on a server that accepts incoming connections. On the client keep
its existing `[Peer] Endpoint` as the primary. For example, on Unix:

~~~sh
sudo wg-engarde up /etc/wireguard/office.conf
sudo wg-engarde status /etc/wireguard/office.conf
sudo wg-engarde down /etc/wireguard/office.conf
~~~

### Mixing native and redundant peers

List every peer once in the WireGuard profile, with its usual `PublicKey`,
`AllowedIPs` and optional `Endpoint`. A passive peer may omit `Endpoint`.
All peers can use the same local `ListenPort`. The usual WireGuard handshake
authenticates the peer in both modes.

For a configured destination, WireGuard can start sending immediately over its
normal UDP route. In parallel, each eligible uplink probes that destination
with a versioned Engarde HELLO. An unanswered probe backs off up to one per
minute per uplink. Once registration succeeds, Engarde copies the encrypted
datagrams onto the live paths. If every path becomes unavailable, the
configured destination can use native UDP until a path validates again.
Explicit path lists, exclusions and destination overrides restrict this
fallback to one eligible path. Native peers initiating towards a passive
profile receive their replies directly from its listen port.

Managed peers distinguish replicated uplinks by a negotiated marker in the
existing four-byte packet type. The gateway restores the original header
before WireGuard verifies the packet. Packet size and tunnel MTU stay the
same. Older Engarde v2 clients that omit this capability can use the shared
listener with one return path. On a profile where multiple peer keys have the
exact same remote IP **and port**, outbound initiation uses native UDP. An
authenticated packet arriving via a marked Engarde path can still establish a
redundant return path for its peer.

### Automatic uplinks

With a single server address in the WireGuard profile, `up office.conf` opens
one UDP path per eligible local interface to that peer. The same discovery
runs independently for each outgoing peer. It follows interface arrivals,
removals and address changes, up to 16 simultaneous paths per peer. It skips
loopback, the managed tunnel, down interfaces and link-local addresses. Each
WAN needs a working route to its destination. On Linux and Windows OS
notifications trigger a rescan; all platforms also scan once per second.
During a change to the only usable WAN, data can be lost until it revalidates.

List interface names with `wg-engarde list-interfaces`. Optionally place
`office.yml` alongside `office.conf`, or use the existing adjacent
`engarde.yml`. An explicit path takes precedence:

~~~sh
sudo wg-engarde up --engarde-config /etc/engarde.yml /etc/wireguard/office.conf
~~~

The existing YAML keys work on discovered paths:

~~~yaml
client:
  excludedInterfaces: [docker0]
  interfaceLabels: {eth0: Fiber, wwan0: LTE}
  dstOverrides:
    - {ifName: wwan0, dstAddr: "198.51.100.1:51820"}
  webManager:
    listenAddr: "127.0.0.1:9001"
~~~

The web manager uses the existing UI and `/api/v1` endpoints. It supports
descriptions, optional Basic authentication, per-interface state and last
activity, temporary include/exclude, toggle and reset. The server view lists
validated client addresses. Both the integrated and relay dashboards report
replication per Engarde transport group. Each successful fan-out counts one
logical datagram and one extra copy per additional successful path. The path
table shows local TX writes and RX copies before WireGuard deduplication.
Counters cover WireGuard packets on validated Engarde paths, including
keepalives. Control messages and native fallback are excluded. Group totals
follow the group lifetime; path totals restart when a path is recreated.
The live multiplier uses counter changes between dashboard polls. Linux reads and sends UDP batches without a
batching timer. Client `writeTimeout` is in milliseconds (default 10,
negative disables it). For a passive server, YAML `server.listenAddr` can
select its public bind address and port; `clientTimeout` sets the lease in
seconds, and `writeTimeout` applies to its UDP writes. Build with
`WEBMANAGER=0 make integrated` for installations without a web manager.

For migration, the client can keep a WireGuard endpoint pointing at the old
local relay and use `client.dstAddr` in YAML as the real server address.
A profile with several distinct peers associates YAML destination overrides
with the peer matching `client.listenAddr` or `client.dstAddr`.
Profiles with outgoing endpoints use the client settings. Passive profiles
use the server settings. The local relay sockets are supplied by the separate
relay mode when needed.

### Explicit paths

To select fixed paths for a particular peer, use
`--extra-path [PRIMARY:PORT=]SECONDARY:PORT[@localPort]`. For that peer this
chooses the explicit list, including its primary endpoint. It is useful for
manually routed networks or source-port policy routing. Other outgoing peers
continue to discover their interfaces. The explicit list is supplied at each
startup; editing the list or the YAML file requires a down/up.

| Platform | Setup and profile behavior |
| --- | --- |
| Linux | Root, TUN, Bash, `wg` and iproute2. Install a compatible `resolvconf` for `DNS` and nftables or iptables for a default tunnel. Supports IPv4/IPv6, AllowedIPs routes, `Table`, MTU, DNS/search, hooks and `SaveConfig` through the embedded wg-quick scripts. |
| macOS | Root, a Bash 4+ on the invoking PATH and the `wg` tool. Uses the system utun, BSD routes and networksetup. Install Bash and wireguard-tools (e.g. Homebrew) and ensure sudo can find that Bash and `wg`. The actual device name, such as `utun4`, appears in status. |
| OpenWrt | The Linux binary for the router architecture, `kmod-tun`, `bash`, `wireguard-tools`, `ip-full`, `coreutils-stat`, and nftables for a default tunnel. DNS/search are registered with netifd for the duration of the tunnel. Configure the interface's firewall zone and forwarding in fw4 as appropriate. The [v2 package feed](https://github.com/porech/openwrt-engarde/tree/v2) adds procd startup and LuCI configuration and replication statistics. Standalone binaries can also start a profile from the CLI. |
| Windows | Install the executable and the matching signed `wintun.dll` from [Wintun](https://www.wintun.net/) in the administrator-protected `%ProgramFiles%\Engarde` directory. From an elevated PowerShell run `wg-engarde.exe up C:\VPN\office.conf`, then `status` or `down` with the same profile. Uses a demand-start Windows service, Wintun, native IP configuration and WireGuard for Windows profile semantics (including its script execution policy). After an unclean stop, use `down` to remove a leftover service before restarting. |

On Ubuntu hosts that enforce an AppArmor profile for `wg`, look for a
denied connection to `/run/wireguard/<interface>.sock` if `wg addconf`
reports “Permission denied”. In `/etc/apparmor.d/local/wg`, allow listing
the socket directory (`owner /run/wireguard/ r,`) and connecting to your
interface's socket (for example `owner /run/wireguard/office.sock rw,`).
Reload the profile with
`sudo apparmor_parser -r /etc/apparmor.d/wg`. [Ubuntu AppArmor guide](https://ubuntu.com/server/docs/how-to/security/apparmor/)

The operating-system setup runs during profile lifecycle or network changes.
WireGuard still performs the handshake and encrypts the data. Use current Engarde v2 at both ends for bidirectional redundancy. For an existing externally managed WireGuard tunnel, keep the
regular relay programs and YAML, or run:

~~~sh
wg-engarde relay client client.yml
wg-engarde relay server server.yml
~~~

Install those relay executables alongside `wg-engarde` or on PATH. The relay
keeps its existing options and web manager.

## Foreground device with external configuration

Build from this directory with Go 1.23.1 or later.

~~~sh
go build -o /tmp/wg-engarde ./cmd/wg-engarde

# Server
/tmp/wg-engarde wg0

# Client with distinct destinations routed over two interfaces
/tmp/wg-engarde -paths 192.0.2.1:51820,198.51.100.1:51820 wg0

# Client using one public endpoint via two gateways
/tmp/wg-engarde -paths 192.0.2.1:51820,192.0.2.1:51820@51821 wg0
~~~

Configure the interface and keys with the ordinary WireGuard tools. Give the
server a listening port and each peer its own allowed IPs. Configure the
client's WG peer endpoint as the first numeric server IP and port. The client
initiates the WireGuard handshake. With a shared destination, configure OS
policy routing for the second UDP source port. The routed test sets this up
on Linux. The CLI currently takes its list of uplinks at startup. A configured
uplink can disappear and return while the tunnel is running.

## Address changes

A fresh signed path proof replaces the previous address of that specific
uplink. Independent uplinks and clients can use overlapping path identifiers.
The server rejects older proofs that would move an active path backwards.
The experimental server accepts ordinary v2 registrations without a path ID
using their original address-based leases. Leases last 12 seconds and healthy
clients renew halfway through. A server hint can start validation sooner when
a data packet arrives from an unknown address.

A validated Engarde identity identifies a group of outer addresses. WireGuard
authenticates its own peers and remembers the logical endpoint supplied by the
Bind. The public Bind API does not expose the authenticated WireGuard peer to
the transport. In particular, if a live IP **and UDP port** are reassigned
before the server has learned the move, that tuple may still resolve to its
previous group until revalidation. Packets sent to an obsolete address also
remain possible before the new proof arrives. The integration experiments
below cover a previous address explicitly released by a successful move.
They do not certify isolation for arbitrary address reuse.

## Reproducing the tests

Run `network/profile.sh` inside a disposable Linux container or OpenWrt VM with
TUN, network namespaces and NET_ADMIN. It creates two WAN paths and tests DNS,
IPv4/IPv6 full-tunnel routing, failover, hooks, status, rollback, SaveConfig and
Table=off. To test hotplug and the web manager, compile `network/testdata/discovery_probe.go` for the guest and run the same script with `DISCOVERY=1 PROBE=/path/to/probe` using a web-enabled binary. The corresponding privileged split-tunnel smoke scripts for native
hosts are `network/profile-darwin.sh` and `network/profile-windows.ps1`.

Use Linux containers with a working TUN device. From this directory, build
both binaries for the **Docker daemon's** architecture. Both use the upstream
version pinned in go.mod. The commands below assume an arm64 Docker daemon.

~~~sh
export WG_GO_BIN=/tmp/engarde-bench-wireguard-go
export WG_ENGARDE_BIN=/tmp/engarde-bench-wg-engarde
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o "$WG_GO_BIN" golang.zx2c4.com/wireguard
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o "$WG_ENGARDE_BIN" ./cmd/wg-engarde
docker build -t engarde-v2-nettest-local ../../tests/network
make -C ../.. frontend
go test -race ./...
python3 -B network/bench.py > lan.jsonl
python3 -B network/bench.py discovery 1
for round in 1 2 3; do
  for mode in pure single replica; do
    python3 -B network/bench.py "$mode" "$round" --wan
  done
done > wan.jsonl
python3 -B network/bench.py replica 1 --startup
python3 -B network/roam.py
python3 -B network/roam.py --shared
python3 -B network/roam.py --managed --shared
python3 -B network/roam.py --auto --shared
python3 -B network/roam.py --mixed
~~~

The LAN benchmark rotates the three modes and measures idle RTT, one TCP
stream and small UDP payloads in four-second intervals. Each RTT run uses 100
pings at 25 ms intervals. It reports reply counts alongside percentiles of
received replies. CPU includes iperf in the VM metric. The process metric
sums the two WireGuard processes.

The WAN test sends 600 numbered 32-byte UDP echo requests per run at 10 ms
intervals. Each direction has 2% random loss and 2 ms jitter. The primary
adds 5 ms one way and the secondary adds 12 ms one way. The returned payload,
duplicate count, delivery rate and RTT percentiles are checked inside the
tunnel.

The roaming tests use distinct WireGuard keys, concurrent pings and
server-initiated bursts targeted at each peer in turn. Packet capture verifies
the outer address and counts every copy of each targeted burst. Autonomous
empty WireGuard keepalives are excluded. Both WireGuard handshake timestamps
and process IDs must survive the changes. The single-public-endpoint variant
puts two Linux routers between the client and a single-homed server.

The mixed run uses an unmodified wireguard-go client alongside an Engarde client with two discovered uplinks. It checks both directions on the wire, including the uplink marker and the number of copies after renumbering and link recovery.
