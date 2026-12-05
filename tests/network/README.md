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
