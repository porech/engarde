# Engarde — Don't lose that packet!

We built Engarde to get live audio back to a radio studio. A 64 kbit/s Opus stream will fit on almost any mobile connection. The hard part is keeping a reporter on air when a perfectly good 4G link disappears halfway through a sentence. Take two modems from different carriers, send the audio over both, and the studio can use whichever copy gets there first. If someone offers you Wi-Fi halfway through the broadcast, Engarde can pick that up too.

**Engarde v2 is in development and is the recommended starting point for new installations.** We plan to make it the default branch under the name `main` and preserve today's `master` as `v1`. [Using v1? Read its guide here.](https://github.com/porech/engarde/tree/master)

**Compatibility:** Engarde v2 is incompatible with Engarde v1. The Engarde client and server must both run v1 or both run v2. Mixed v1/v2 deployments are unsupported, including during upgrades. Upgrade both ends together. A standard WireGuard peer can still connect to a v2 managed profile over a single path.

## How does it work?

Imagine the laptop has Wi-Fi and LTE, and the studio has a single public UDP port. When the laptop sends an audio packet into the tunnel, WireGuard encrypts it once. Engarde sends that encrypted packet over each validated uplink. WireGuard at the studio accepts the first valid copy and discards duplicates. The studio sends replies back over the paths registered for that laptop. The audio application sees one ordinary tunnel in both directions.

WireGuard already supports roaming. What matters for live audio is **when the second link carries traffic**. With Engarde, the LTE copy is already on its way when Wi-Fi stalls. There is no failover timer to wait out. If both links lose the same packet, it can still be lost. Two links that share a congested gateway can stall together.

## What's the catch?

Both connections carry the whole stream. On two healthy uplinks, budget roughly twice the usual tunnel traffic across the two data plans. Each one needs enough bandwidth to carry the stream on its own. For a live broadcast, we'd happily spend those extra kilobits to keep a sentence on air.

## What do I gain over v1?

**A shorter path for each packet.** v1 handed encrypted packets to a separate UDP relay on each host. In v2 managed mode, `wg-engarde` runs wireguard-go and sends the copies directly from its UDP transport. That removes the local relay socket hop on each end. On Linux it also handles packets in batches, without waiting to fill a batch. Replication adds no bytes to a WireGuard data packet. Each extra copy still costs bandwidth and CPU.

How much difference does that make? Here is the median **TCP throughput received inside the tunnel** in three runs on the same two-vCPU Linux ARM64 VM. We used one uncapped stream in each direction. With two uplinks, each carried a copy of the same stream.

| Tunnel | Uplinks | Laptop → studio | Studio → laptop |
| --- | ---: | ---: | ---: |
| v1 relay | 1 | 1.34 Gbit/s | 1.30 Gbit/s |
| v2 managed | 1 | 4.42 Gbit/s | 2.91 Gbit/s |
| v1 relay | 2 | 0.71 Gbit/s | 0.77 Gbit/s |
| v2 managed | 2 | 2.98 Gbit/s | 2.08 Gbit/s |
| Plain Linux kernel WireGuard | 1 | 5.86 Gbit/s | 5.90 Gbit/s |

For the two-uplink radio setup, v2 managed carried **4.2× as much application traffic upstream and 2.7× downstream** as the v1 relay. The kernel WireGuard row gives the single-link reference for this VM. If you choose the standalone v2 relay, its throughput tracked the v1 relay closely in our separate fixed-rate UDP tests. [TCP test setup and raw results](tests/network/README.md#single-stream-tcp-capacity) · [UDP relay measurements](tests/network/README.md#reference-measurements)

For the live-radio case, we also tested the integrated transport with 32-byte UDP echo packets and 2% simulated loss in each direction on each path. Across three runs, one path returned 1,723 of 1,800 echoes. Two paths returned 1,799, with zero duplicates delivered to the application. Median round-trip time was about 12 ms in both configurations. This was a Linux VM test of the v2 transport with fixed paths. [Managed benchmark and test conditions](experiments/wg-bind/README.md#reproducing-the-tests)

**One listener, separate return paths for each client.** A v1 relay kept one list of recently seen addresses and copied return traffic to that list. WireGuard encrypted the contents, but another address on the list could receive copies of someone else's encrypted traffic. Running a separate server per client kept those lists apart.

In v2, the server challenges each new return address. The client proves it can receive the challenge there and signs the response with a temporary Engarde key generated at startup. The server groups that client's validated paths and sends its return traffic to that group. A data packet alone cannot add or renew an address. WireGuard still decides which peer may use the tunnel, using the public keys in your profile. There is no additional shared secret to distribute. If a network reassigns the same public IP **and** UDP port before a move is validated, an encrypted packet can still go to the previous address during that transition. [Path validation protocol](docs/protocol-v2.md) · [Address changes](experiments/wg-bind/README.md#address-changes)

## Getting started

Sign in to GitHub, open a successful v2 build and download the artifact for your operating system. Inside it, extract the archive for your CPU. It contains `wg-engarde`, the two standalone relay programs and their license notices. The artifact includes SHA-256 checksums. [Download a v2 development build](https://github.com/porech/engarde/actions/workflows/build.yml?query=branch%3Av2) · [Build from source](BUILDING.md)

### One studio, one laptop, two Internet connections

1. Install `wg-engarde` on both hosts and check the requirements for your OS. Linux needs TUN, Bash, `wg` and iproute2. macOS needs `wg` and Bash 4+ on the path used by sudo. On Windows, install the matching Wintun DLL alongside the executable and use an elevated PowerShell. On OpenWrt, install the v2 packages, select the profile in LuCI and configure the firewall zone and forwarding. [OpenWrt installation and LuCI guide](https://github.com/porech/openwrt-engarde/tree/v2) [Platform setup](experiments/wg-bind/README.md#managed-profiles)
2. Prepare a WireGuard profile on each host. You can reuse existing keys and tunnel addresses. Here is a minimal pair for this example. Replace the key placeholders and the example public address with your own. Allow or forward UDP 51820 to the studio. Each laptop uplink needs a working route to that address.

**Studio — `studio.conf`**

```ini
[Interface]
PrivateKey = <studio-private-key>
Address = 192.168.5.1/24
ListenPort = 51820

[Peer]
PublicKey = <laptop-public-key>
AllowedIPs = 192.168.5.2/32
```

**Laptop — `field.conf`**

```ini
[Interface]
PrivateKey = <laptop-private-key>
Address = 192.168.5.2/24

[Peer]
PublicKey = <studio-public-key>
AllowedIPs = 192.168.5.1/32
Endpoint = 198.51.100.32:51820
```

3. Start the profiles. On Linux or macOS, with the files in the current directory, run `sudo wg-engarde up ./studio.conf` at the studio and `sudo wg-engarde up ./field.conf` on the laptop. Engarde creates the virtual interface, assigns its addresses, installs the profile's routes and discovers eligible uplinks. On Windows the equivalent command is `wg-engarde.exe up C:\VPN\field.conf`.
4. From the laptop, ping `192.168.5.1`. Once both paths are carrying traffic, disconnect Wi-Fi and watch the ping over LTE. Reconnect Wi-Fi and watch it rejoin. Use `sudo wg-engarde status ./field.conf` to inspect the tunnel and `sudo wg-engarde down ./field.conf` to stop it.

### What if I have more than one laptop?

Add one `[Peer]` per laptop to the studio profile, each with its own public key and tunnel address in `AllowedIPs`. All of them can use the same studio port. An ordinary WireGuard client can join too. It exchanges ordinary WireGuard traffic on one path. Two Engarde endpoints negotiate replication automatically, so you only list each peer once.

### What if each cable leads to a different address?

Say two studio machines are connected by separate Ethernet runs. Put the first destination in the peer's usual WireGuard `Endpoint`. If the second cable is on `eth1` and reaches the other machine at `192.168.2.2`, put this in `field.yml` alongside `field.conf` on the initiating machine. The other interfaces keep using the primary endpoint.

```yaml
client:
  dstOverrides:
    - ifName: eth1
      dstAddr: "192.168.2.2:51820"
```

## How can I see whether both links are doing any work?

Enable the embedded web manager in the optional YAML next to your profile. For the laptop, add these settings under `client` in `field.yml`, then bring the profile down and up again. Use your actual interface names (`wg-engarde list-interfaces` will show them).

```yaml
client:
  interfaceLabels: {wlan0: Wi-Fi, wwan0: LTE}
  webManager:
    listenAddr: "127.0.0.1:9001"
```

Open `http://127.0.0.1:9001` on the laptop while the ping is running. Look at TX and RX for each path and the live replication factor. With two working paths, 20 outgoing tunnel datagrams should produce 20 extra copies and a factor near 2. A path can stay listed until its registration expires, so watch the counters as you unplug a link. On a passive studio server, use `server.webManager` to see the registered client addresses. [Dashboard, exclusions and authentication](experiments/wg-bind/README.md#automatic-uplinks)

## Can I keep my existing WireGuard interface?

Yes. Use the v2 `engarde-client` and `engarde-server` relay programs if the kernel, a router or another application already manages WireGuard for you. Upgrade both Engarde ends together because v1 and v2 use incompatible signaling. To switch to managed mode instead, stop the old tunnel and relay, set the client's WireGuard `Endpoint` to the studio's public address, and start the profile with `wg-engarde up`. [Relay setup and examples](docs/relay.md) · [Sample YAML](engarde.yml.sample)

## Can I ask for help?

Of course! If a setup behaves differently from what you expected, tell us which platforms and uplinks you're using and what you see in the dashboard. [Open an issue](https://github.com/porech/engarde/issues)

Engarde is distributed under the [GNU GPL v2](LICENSE.txt). The logo is based on the Go gopher designed by Renée French and licensed under [Creative Commons Attribution 3.0](https://creativecommons.org/licenses/by/3.0/).
