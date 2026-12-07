# Network resilience tests

Run the suite against a Linux Docker engine with kernel WireGuard, bridge networking and the netem queue discipline. The host needs Go and Python 3.8 or newer. From a fresh checkout, build the embedded web manager with `make frontend` first.

```sh
python3 tests/network/run.py --lease 30 --soak 145
python3 tests/network/run.py --case flaps --lease 6 --soak 145
python3 tests/network/run.py --case nat-restart --lease 30
python3 tests/network/run.py --case cold
python3 tests/network/run.py --case simultaneous
python3 tests/network/run.py --case keepalive
```

The runner compiles the current client and server for the Docker engine's architecture. It creates private bridges, starts three containers, and generates ephemeral WireGuard keys inside them. Only the test containers receive NET_ADMIN. The runner removes its containers and networks on exit. Docker caches the test tools image.

The main scenario sends numbered UDP payloads in both directions through two kernel WireGuard tunnels sharing one Engarde server. Payload sizes range from 32 to 1392 bytes. The receiver checks the source, length, contents and sequence numbers. Each line shows delivered versus sent packets for both directions. The first-arrival time uses the shared Linux host's monotonic clock. The suite also checks a single TCP connection across complete path loss.

The scenarios exercise interface removal, reattachment under a new IP, high latency, asymmetric failures, packet loss, duplication, reordering, server and client restarts, a temporarily unavailable WireGuard backend, lost signaling messages, NAT rebinding and path expiry. The test NAT uses an ordinary UDP socket whose public address and port can be changed independently of the client. A 145-second soak checks that an actual WireGuard rekey occurred. The separate flapping test keeps sending through repeated alternating path outages.

Use the cold-peer comparison to measure resumption after 190 seconds of inactivity. One tunnel runs through Engarde and another goes directly over the same Docker bridge. One side initiates the handshake before the steady bidirectional measurement.

The simultaneous-initiation diagnostic creates fresh WireGuard peer state, sets 80 ms of delay in each direction and starts traffic at both ends on a common clock. It prints the direct control and Engarde results even if both stall. It also checks one-sided initiation and subsequent traffic. The keepalive case sets WireGuard PersistentKeepalive to 25 seconds on each client, lets the applications idle for 190 seconds, verifies the age of both handshakes and repeats the synchronized traffic test.

## Throughput and process CPU

`benchmark.py` compares pairs of Linux client and server binaries on the same Docker engine. Each trial creates a WireGuard tunnel and sends UDP payloads (1200 bytes by default, configurable with `--payload`) with iperf3 in each direction separately. One or two isolated bridges carry the replicated traffic. The runner checks the packet counters on each client interface and records the offered, sent and received rates, UDP loss and CPU used by each Engarde process. CPU is user plus system time divided by the traffic duration, with 100% representing one core. The iperf3 processes and kernel WireGuard workers are outside the process CPU measurement.

Prepare a directory for each build. Use the architecture of the Docker engine (for example `arm64`), and the same Go version for every revision. From each checkout, after `make frontend`, run:

```sh
out=/tmp/engarde-bench-v2   # choose a different directory for each revision
mkdir -p "$out"
for role in client server; do
    CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o "$out/$role" "./cmd/engarde-$role"
done
```

Run the benchmark from the v2 checkout. Each line of output is one JSON measurement. Repeats alternate build order. Keep the engine idle during the run, compare the medians at equal delivered throughput, and check loss before interpreting CPU under saturation.

```sh
python3 tests/network/benchmark.py /tmp/engarde-bench-master /tmp/engarde-bench-v2 \
    --paths 1 2 --rates 100 300 600 --seconds 6 --repeat 3 > results.jsonl
```

### Reference measurements

The table shows the median of three runs of the command above on a Linux ARM64 Docker VM with two vCPUs. Both revisions used Go 1.26.4, kernel WireGuard, one Engarde client and one server. CPU is the median of the sum of both processes, measured as a percentage of one core. Upstream and downstream ran separately. These measurements cover virtual network interfaces. Router CPUs and physical interfaces may yield different results.

| Paths | Offered Mbit/s | CPU upstream, master / v2 | CPU downstream, master / v2 |
| --- | ---: | ---: | ---: |
| 1 | 100 | 35.4 / 34.4 | 35.1 / 33.7 |
| 1 | 300 | 42.3 / 42.3 | 41.7 / 40.5 |
| 1 | 600 | 58.5 / 58.3 | 58.3 / 57.0 |
| 2 | 100 | 39.2 / 39.0 | 45.1 / 45.3 |
| 2 | 300 | 52.6 / 52.2 | 62.9 / 63.4 |
| 2 | 600 | 74.4 / 74.7 | 79.4 / 80.2 |

At 600 Mbit/s on two paths, median v2 delivery was 599.11 Mbit/s upstream and 599.67 Mbit/s downstream, with 0.131% and 0.054% UDP loss respectively. Master (`3492df90`) delivered 598.48 and 599.75 Mbit/s. A separate CPU profile of v2 (`79c74f0f`) at that load attributed 81% of client samples and 83% of server samples to the Linux system call entry point.

Two additional four-second trials per direction used 128-byte payloads on two paths. Both revisions delivered 25 Mbit/s without loss. At 100 Mbit/s offered (about 98,000 application packets per second), v2 delivered 91.46 Mbit/s upstream and 97.43 downstream. Master delivered 91.35 and 97.62 Mbit/s. These packet-rate limits were measured on the entire tunnel and VM.

A local experiment connected each client UDP socket to its fixed server endpoint. At 300 and 600 Mbit/s with 1200-byte payloads it saved 0.6–1.2 percentage points of combined CPU in the median of three trials. With 128-byte payloads at 100 Mbit/s it delivered 93.31 Mbit/s upstream and 99.02 downstream in two trials. CPU stayed close to baseline. The production client retains its existing UDP socket behavior.

## Single-stream TCP capacity

Use [compare_tunnels.py](compare_tunnels.py) to compare the v1 relay with kernel WireGuard, the v2 managed profile with automatic uplink discovery, and kernel WireGuard on its own. Run the script from a v2 checkout with a Linux Docker engine that provides kernel WireGuard and `/dev/net/tun`. Both peers and the traffic generator share that engine.

Prepare the v1 relay executables for the Docker engine architecture as above and name them `client` and `server` in the same directory. Build the v2 managed executable for the same architecture and with the same Go version. For example, on an ARM64 engine, from the v2 repository root after `make frontend`:

```sh
(cd experiments/wg-bind && GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o /tmp/wg-engarde ./cmd/wg-engarde)
docker build -t engarde-v2-nettest-local tests/network
python3 -B tests/network/compare_tunnels.py /tmp/engarde-bench-master /tmp/wg-engarde > tcp.jsonl
```

Each of three rounds rotates the order of the five configurations and creates a fresh tunnel for each. iperf3 runs one uncapped TCP stream in each direction separately, omitting a one-second warm-up and measuring five seconds. Rates are application data received inside the tunnel. Client-interface byte counters check that each replicated path carries at least 90% of the bytes seen on the busiest path in that direction. The figures describe the virtual LAN and its shared CPU budget.

The [reference results](tcp-capacity.jsonl) cover v1 `5753a7bd` and v2 `32682957` built with Go 1.26.4, using iperf3 3.19.1, a 1420-byte tunnel MTU and two shared vCPUs on Linux 6.8.0-117-generic ARM64. Each record contains receiver bit/s and outer byte counts. Upstream is client to server. The [README comparison](../../README.md#what-do-i-gain-over-v1) uses the median of the three receiver rates for each configuration and direction.
