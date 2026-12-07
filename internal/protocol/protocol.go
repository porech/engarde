// Package protocol implements the Engarde UDP control protocol. WireGuard data
// uses native framing unless the peers negotiate marked uplinks.
package protocol

import (
	"bytes"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"net"
	"time"
)

const (
	Magic               = "ENGD"
	Major               = 2
	Hello          byte = 1
	Challenge      byte = 2
	Proof          byte = 3
	Ready          byte = 4
	Revalidate     byte = 5
	header              = 8
	maxFrame            = 1200
	helloCore           = 48
	challengeCore       = 76
	CookieLifetime      = 5 * time.Second
)

type Key [ed25519.PublicKeySize]byte
type Secret [32]byte

// Data recognizes the four WireGuard v1 message layouts. The little-endian
// type (including three reserved zeros) is disjoint from the ASCII magic.
func Data(p []byte) bool {
	return dataWithMarker(p, 0)
}

// UplinkMarker replaces the fourth byte of a WireGuard header on negotiated
// client-to-server paths. Restore zero before passing the packet to WireGuard.
const UplinkMarker byte = 0xe2

func MarkedUplink(p []byte) bool { return dataWithMarker(p, UplinkMarker) }

func dataWithMarker(p []byte, marker byte) bool {
	if len(p) < 4 {
		return false
	}
	switch binary.LittleEndian.Uint32(p) ^ (uint32(marker) << 24) {
	case 1:
		return len(p) == 148
	case 2:
		return len(p) == 92
	case 3:
		return len(p) == 64
	case 4:
		return len(p) >= 32
	}
	return false
}

func frame(kind byte, body []byte) []byte {
	b := make([]byte, header+len(body))
	copy(b, Magic)
	b[4] = Major
	b[5] = kind
	binary.BigEndian.PutUint16(b[6:], uint16(len(body)))
	copy(b[header:], body)
	return b
}

func Kind(p []byte) byte {
	if len(p) < header || len(p) > maxFrame || string(p[:4]) != Magic || p[4] != Major || int(binary.BigEndian.Uint16(p[6:])) != len(p)-header {
		return 0
	}
	return p[5]
}

// Each trailing extension is a uint16 type and uint16 size followed by its
// value. No critical extensions are implemented in the base protocol.
func extensions(p []byte) bool {
	for len(p) > 0 {
		if len(p) < 4 || p[0]&0x80 != 0 {
			return false
		}
		n := int(binary.BigEndian.Uint16(p[2:]))
		if len(p) < 4+n {
			return false
		}
		p = p[4+n:]
	}
	return true
}

func body(p []byte, kind byte, core int) ([]byte, bool) {
	if Kind(p) != kind || len(p) < header+core || !extensions(p[header+core:]) {
		return nil, false
	}
	return p[header:], true
}

// Capabilities are offered in HELLO and selected in CHALLENGE. A missing
// list selects the baseline. Unassigned bits can be offered independently.
type Capabilities uint64

const FastRevalidation Capabilities = 1
const MarkedUplinks Capabilities = 1 << 1

func capabilities(ext []byte) (Capabilities, bool) {
	var caps Capabilities
	seen := false
	// body() already checked TLV boundaries and critical types.
	for len(ext) > 0 {
		size := int(binary.BigEndian.Uint16(ext[2:]))
		if binary.BigEndian.Uint16(ext) == 1 {
			if size != 8 || seen {
				return 0, false
			}
			caps = Capabilities(binary.BigEndian.Uint64(ext[4:]))
			seen = true
		}
		ext = ext[4+size:]
	}
	return caps, true
}

func appendCapabilities(b []byte, caps Capabilities) []byte {
	if caps == 0 {
		return b
	}
	var tlv [12]byte
	binary.BigEndian.PutUint16(tlv[:], 1)
	binary.BigEndian.PutUint16(tlv[2:], 8)
	binary.BigEndian.PutUint64(tlv[4:], uint64(caps))
	return append(b, tlv[:]...)
}

func NewHello(key Key) ([]byte, error) {
	return newHello(key, FastRevalidation)
}

func NewMixedHello(key Key) ([]byte, error) {
	return newHello(key, FastRevalidation|MarkedUplinks)
}

func newHello(key Key, offered Capabilities) ([]byte, error) {
	// Padding TLV makes HELLO at least as large as the stateless CHALLENGE.
	b := make([]byte, challengeCore)
	copy(b, key[:])
	_, err := rand.Read(b[32:helloCore])
	if err != nil {
		return nil, err
	}
	binary.BigEndian.PutUint16(b[helloCore+2:], challengeCore-helloCore-4)
	return frame(Hello, appendCapabilities(b, offered)), nil
}

// PathID identifies one uplink for the lifetime of a client identity. Type 2
// is an optional TLV. The server echoes it inside the signed path challenge.
type PathID [16]byte

func NewPathHello(key Key, id PathID) ([]byte, error) {
	hello, err := NewMixedHello(key)
	if err != nil {
		return nil, err
	}
	var field [4 + 16]byte
	binary.BigEndian.PutUint16(field[:], 2)
	binary.BigEndian.PutUint16(field[2:], 16)
	copy(field[4:], id[:])
	return frame(Hello, append(hello[header:], field[:]...)), nil
}

// pathField accepts an extension block already checked by body.
func pathField(ext []byte) (field []byte, valid bool) {
	for len(ext) > 0 {
		n := 4 + int(binary.BigEndian.Uint16(ext[2:]))
		if binary.BigEndian.Uint16(ext) == 2 {
			if field != nil || n != 20 {
				return nil, false
			}
			field = ext[:n]
		}
		ext = ext[n:]
	}
	return field, true
}

// ProofRoute reads the path ID and capabilities after Verify authenticates the proof.
func ProofRoute(proof []byte) (id PathID, named bool, selected Capabilities) {
	const start = header + ed25519.PublicKeySize + ed25519.SignatureSize
	if len(proof) < start+header {
		return
	}
	end := start + header + int(binary.BigEndian.Uint16(proof[start+6:]))
	if end > len(proof) {
		return
	}
	b, ok := body(proof[start:end], Challenge, challengeCore)
	if !ok {
		return
	}
	ext := b[challengeCore:]
	selected, _ = capabilities(ext)
	field, ok := pathField(ext)
	if ok && field != nil {
		copy(id[:], field[4:])
		named = true
	}
	return
}

func cookie(secret Secret, addr *net.UDPAddr, key Key, challenge []byte) []byte {
	h := hmac.New(sha256.New, secret[:])
	h.Write([]byte("engarde/v2/path-cookie"))
	h.Write(addr.IP.To16())
	var port [2]byte
	binary.BigEndian.PutUint16(port[:], uint16(addr.Port))
	h.Write(port[:])
	h.Write(key[:])
	h.Write(challenge[:header+44])
	h.Write(challenge[header+challengeCore:])
	return h.Sum(nil)
}

func NewChallenge(secret Secret, addr *net.UDPAddr, hello []byte, now time.Time, lease uint32) []byte {
	return challenge(secret, addr, hello, now, lease, false)
}

// A mixed listener reserves all unmarked packets for native WireGuard. Only
// clients offering marked uplinks can register a redundant return path.
func NewMixedChallenge(secret Secret, addr *net.UDPAddr, hello []byte, now time.Time, lease uint32) []byte {
	return challenge(secret, addr, hello, now, lease, true)
}

func challenge(secret Secret, addr *net.UDPAddr, hello []byte, now time.Time, lease uint32, mixed bool) []byte {
	h, ok := body(hello, Hello, helloCore)
	if !ok || len(hello) < header+challengeCore {
		return nil
	}
	offered, ok := capabilities(h[helloCore:])
	if !ok {
		return nil
	}
	supported := FastRevalidation
	if mixed {
		supported |= MarkedUplinks
	}
	var key Key
	copy(key[:], h)
	b := make([]byte, challengeCore)
	digest := sha256.Sum256(hello)
	copy(b, digest[:])
	binary.BigEndian.PutUint64(b[32:], uint64(now.UnixNano()/int64(time.Millisecond)))
	binary.BigEndian.PutUint32(b[40:], lease)
	field, ok := pathField(h[helloCore:])
	if !ok {
		return nil
	}
	p := frame(Challenge, append(appendCapabilities(b, offered&supported), field...))
	if len(p) > len(hello) {
		return nil
	}
	copy(p[header+44:], cookie(secret, addr, key, p))
	return p
}

func NewProof(priv ed25519.PrivateKey, hello, challenge []byte) ([]byte, time.Duration, Capabilities) {
	b, ok := body(challenge, Challenge, challengeCore)
	if !ok || len(hello) == 0 {
		return nil, 0, 0
	}
	helloBody, ok := body(hello, Hello, helloCore)
	if !ok {
		return nil, 0, 0
	}
	offered, ok := capabilities(helloBody[helloCore:])
	if !ok {
		return nil, 0, 0
	}
	offeredPath, valid := pathField(helloBody[helloCore:])
	if !valid {
		return nil, 0, 0
	}
	echoedPath, valid := pathField(b[challengeCore:])
	if !valid || (echoedPath != nil && !bytes.Equal(offeredPath, echoedPath)) {
		return nil, 0, 0
	}
	selected, ok := capabilities(b[challengeCore:])
	if !ok || selected&^(offered&(FastRevalidation|MarkedUplinks)) != 0 {
		return nil, 0, 0
	}
	digest := sha256.Sum256(hello)
	lease := time.Duration(binary.BigEndian.Uint32(b[40:])) * time.Second
	if !bytes.Equal(b[:32], digest[:]) || lease == 0 || header+96+len(challenge) > maxFrame {
		return nil, 0, 0
	}
	// Bind the signature to the complete, versioned challenge, including its
	// extensions. The cookie binds the HELLO transcript, endpoint and identity.
	payload := append([]byte(nil), priv[32:]...)
	payload = append(payload, ed25519.Sign(priv, challenge)...)
	payload = append(payload, challenge...)
	return frame(Proof, payload), lease, selected
}

func Verify(secret Secret, addr *net.UDPAddr, p []byte, now time.Time) (Key, time.Time, bool) {
	var key Key
	const start = header + ed25519.PublicKeySize + ed25519.SignatureSize
	if Kind(p) != Proof || len(p) < start+header {
		return key, time.Time{}, false
	}
	end := start + header + int(binary.BigEndian.Uint16(p[start+6:]))
	if end > len(p) || !extensions(p[end:]) {
		return key, time.Time{}, false
	}
	challenge := p[start:end]
	b, ok := body(challenge, Challenge, challengeCore)
	if !ok {
		return key, time.Time{}, false
	}
	copy(key[:], p[header:])
	stamp := int64(binary.BigEndian.Uint64(b[32:]))
	nowMS := now.UnixNano() / int64(time.Millisecond)
	if stamp > nowMS || stamp < nowMS-int64(CookieLifetime/time.Millisecond) || !hmac.Equal(b[44:76], cookie(secret, addr, key, challenge)) {
		return key, time.Time{}, false
	}
	expiry := time.Unix(0, stamp*int64(time.Millisecond)).Add(time.Duration(binary.BigEndian.Uint32(b[40:])) * time.Second)
	if !now.Before(expiry) || !ed25519.Verify(key[:], challenge, p[header+32:start]) {
		return key, time.Time{}, false
	}
	return key, expiry, true
}

func NewReady(proof []byte) []byte {
	digest := sha256.Sum256(proof)
	return frame(Ready, digest[:])
}

func AcceptReady(p, proof []byte) bool {
	b, ok := body(p, Ready, 32)
	if !ok || len(proof) == 0 {
		return false
	}
	d := sha256.Sum256(proof)
	return hmac.Equal(d[:], b[:32])
}

func NewRevalidate() []byte { return frame(Revalidate, nil) }

func IsRevalidate(p []byte) bool {
	_, ok := body(p, Revalidate, 0)
	return ok
}
