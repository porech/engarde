# Engarde UDP protocol v2

A client represents one WireGuard installation. All its interfaces share one Ed25519 key pair generated at process startup. A server groups validated public UDP endpoints by that public key and uses one connected UDP socket per group toward its configured WireGuard backend. The backend learns a distinct endpoint for each client through WireGuard roaming. Engarde never needs the WireGuard private key, the public-key list or a configured shared secret.

## Datagram formats

One UDP datagram contains one WireGuard packet or one control frame. Baseline WireGuard packets retain their original bytes and MTU. The first four bytes encode WireGuard message types 1 through 4 in little-endian order. The three handshake message sizes are 148, 92 and 64 bytes. Transport messages are at least 32 bytes. WireGuard performs cryptographic validation.

Control frames start with a fixed eight-byte header. All control integers are unsigned and big-endian.

| Offset | Bytes | Field |
| --- | --- | --- |
| 0 | 4 | ASCII `ENGD` |
| 4 | 1 | Protocol major, currently 2 |
| 5 | 1 | Message type |
| 6 | 2 | Body length, exactly the remaining datagram length |

The maximum control datagram is 1200 bytes, including the header. Each type has a stable core followed by zero or more TLVs. A TLV contains a 16-bit type, a 16-bit byte length and that many value bytes. Unknown types with bit 15 clear are skipped. Unknown types with bit 15 set invalidate the whole frame. Malformed frames, unknown messages and unsupported majors are silently dropped. They never enter the WireGuard data path.

| Type | Name | Core fields in wire order |
| --- | --- | --- |
| 1 | HELLO | Client public key (32), fresh random attempt nonce (16) |
| 2 | CHALLENGE | SHA-256 of exact HELLO (32), server issue time in Unix milliseconds (8), lease in seconds (4), cookie (32) |
| 3 | PROOF | Client public key (32), Ed25519 signature (64), complete CHALLENGE frame including its own header and TLVs |
| 4 | READY | SHA-256 of exact PROOF (32) |
| 5 | REVALIDATE | Empty |

For example, the complete baseline REVALIDATE datagram is `45 4e 47 44 02 05 00 00` in hex.

## Extensions and compatibility

TLV 0 is padding. Senders fill it with zeros and receivers ignore its value. TLV 1 in HELLO and CHALLENGE is a capabilities bitmap, exactly eight bytes and at most one occurrence. Missing means zero. The client offers bits, the server selects the intersection with its supported set, and the client rejects any unoffered selection. Bit 0 allows the client to act on an early REVALIDATE hint. The baseline works through periodic renewal. Bit 1 negotiates marked client-to-server WireGuard datagrams on a shared native/Engarde listener. On a validated marked uplink the sender replaces byte 3 of the four-byte WireGuard type (zero-based offset) with `0xe2`. Bytes 0–2 and the message size retain their normal WireGuard values. The receiver checks the marked layout and the source lease, restores byte 3 to zero, then hands the whole packet to WireGuard for authentication. Server-to-client packets use the original header on the registered uplink socket. The marker adds zero bytes. Remaining bits are unassigned.

On the shared listener, unmarked WireGuard datagrams always enter the native receive path, even if the source IP and port still have an Engarde lease. A baseline v2 client can obtain READY and exchange native packets with one return path. Only a verified proof selecting bit 1 registers a redundant return group there. Dedicated Engarde-only listeners retain baseline framing.

The wireguard-go Bind experiment uses optional TLV 2 for a 16-byte client-generated path identifier. HELLO offers it and CHALLENGE echoes it. The field occurs at most once in each message. The cookie and client signature cover the echo. A verified proof lets the server replace the old tuple for the same client identity and path ID while keeping the other paths. Without an echo, address-based leases apply. Path IDs appear only in control frames.

Use a new optional TLV for advisory metadata. A feature that changes behavior needs explicit agreement in HELLO and CHALLENGE before use. Assign another capability bit or a new negotiation TLV when the bitmap fills. Put parameters requiring integrity in these two messages, which are bound into the cookie and signature. Future extensions to READY or REVALIDATE must treat their contents as unauthenticated hints. Reserve a new major for incompatible changes to the baseline. Keep major, message and extension assignments stable and retain older decoders when supporting older majors. The legacy, unversioned protocol has no fallback.

## Path validation and forwarding

1. On a new interface the client immediately sends HELLO, independently of WireGuard traffic. It adds enough padding for the server to send its complete CHALLENGE within the request's byte budget.
2. The server replies without allocating a group or recording the sender. Its cookie is HMAC-SHA-256 keyed by a random 32-byte server secret generated at startup. The input, in order, is ASCII `engarde/v2/path-cookie`, the 16-byte source IP (IPv4-mapped representation), the two-byte source port, the 32-byte client public key, and the complete CHALLENGE frame with the 32 cookie bytes omitted. The transmitted header retains the full body length.
3. The client checks the configured server endpoint, HELLO digest and selected capabilities, then signs the exact CHALLENGE frame with its ephemeral private key. The server checks its cookie against the observed source endpoint and rejects future or more than five-second-old cookies before verifying the signature.
4. After verification the server adds the path to the group, subject to resource limits, and sends READY. The client enables data on that path only after the receipt matches its outstanding proof. Duplicate proofs are idempotent. Lease expiry is measured from challenge issuance, so replaying a proof never extends it. Client and server need no clock synchronization.
5. The client renews halfway through the advertised lease. Existing traffic continues during renewal until expiry. Lost control messages are retried. Data never creates or renews a path. Unrecognized or expired endpoints sending a WireGuard packet receive at most an eight-byte REVALIDATE hint. A hint can prompt a rate-limited fresh exchange. Only a verified exchange can grant or extend a lease, and a hint leaves any existing lease in force. An address or port change needs only a fresh exchange using the same client identity. No reachable previous interface is needed.

Return packets are copied only to live paths in their originating socket's group. An active endpoint cannot simultaneously belong to two identities. When the last path expires the server closes the backend socket and removes the group. A later registration is sufficient to recreate it. WireGuard can learn the new backend socket on the next authenticated inbound WireGuard packet. A client restart generates a new identity. If NAT preserves an existing public endpoint, a newly verified proof transfers that endpoint to the new group. The server requires a strictly later cookie issuance time for the transfer, so a delayed proof from the former group cannot reverse it. Each group uses its own backend socket.

The default lease is 30 seconds (`server.clientTimeout`). The implementation bounds live groups at 256 and paths per group at 16. With the default capability and no packet loss, a validation costs 96 + 96 + 200 + 40 = 432 UDP payload bytes per path, normally twice per lease. Data has zero added bytes and requires no Engarde signatures or MACs.

Registration establishes path reachability and continuity of a client process. Anyone able to complete a fresh exchange may create a group within the limits. WireGuard remains responsible for peer authorization and encryption. Engarde control alone does not authenticate the server against an active network intermediary. The bounds limit resource use, but reachable clients can compete for available slots.

After an Engarde client restart, its first outbound WireGuard datagram also supplies the local return address. After a server restart or removal of the final path, the first authenticated uplink packet lets WireGuard learn the new backend socket. Downlink-only applications can use WireGuard PersistentKeepalive to supply that uplink during idle periods. A datagram that arrives during rediscovery can be lost.
