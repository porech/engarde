package protocol

import (
	"bytes"
	"crypto/ed25519"
	"encoding/binary"
	"encoding/hex"
	"net"
	"testing"
	"time"
)

func material() (ed25519.PrivateKey, Key) {
	priv := ed25519.NewKeyFromSeed(make([]byte, 32))
	var key Key
	copy(key[:], priv[32:])
	return priv, key
}
func extra(p []byte, tlv ...byte) []byte {
	return frame(Kind(p), append(append([]byte(nil), p[header:]...), tlv...))
}

func TestFramingAndNegotiation(t *testing.T) {
	priv, key := material()
	addr := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1234}
	now := time.Unix(42, 0)
	var secret Secret
	b, err := NewHello(key)
	if err != nil {
		t.Fatal(err)
	}
	// An independent implementation can start with the minimal padded HELLO.
	base := frame(Hello, b[header:header+challengeCore])
	for _, tc := range []struct {
		name  string
		hello []byte
		want  Capabilities
	}{
		{"baseline", base, 0}, {"current", b, FastRevalidation},
		{"future optional TLV", extra(b, 0x12, 0x34, 0, 1, 7), FastRevalidation},
		{"unknown capability", frame(Hello, appendCapabilities(base[header:], 1<<55|FastRevalidation)), FastRevalidation},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := NewChallenge(secret, addr, tc.hello, now, 30)
			if len(c) == 0 || len(c) > len(tc.hello) {
				t.Fatal("invalid challenge size")
			}
			p, lease, features := NewProof(priv, tc.hello, c)
			if features != tc.want || lease != 30*time.Second {
				t.Fatal("bad selection")
			}
			got, until, ok := Verify(secret, addr, p, now)
			if !ok || got != key || !until.Equal(now.Add(lease)) {
				t.Fatal("invalid proof")
			}
			if !AcceptReady(NewReady(p), p) {
				t.Fatal("invalid receipt")
			}
		})
	}
	for _, invalid := range [][]byte{
		extra(b, 0x80, 2, 0, 0), extra(b, 0, 3, 0, 1), extra(b, 0, 1, 0, 0),
		append(append([]byte(nil), b...), 0), b[:6], frame(Hello, make([]byte, maxFrame)), frame(Hello, b[header:header+helloCore]),
	} {
		if NewChallenge(secret, addr, invalid, now, 30) != nil {
			t.Fatal("accepted malformed or unsupported hello")
		}
	}
	future := append([]byte(nil), b...)
	future[4]++
	if NewChallenge(secret, addr, future, now, 30) != nil || Data(future) {
		t.Fatal("future major accepted")
	}
	c := NewChallenge(secret, addr, b, now, 30)
	binary.BigEndian.PutUint64(c[len(c)-8:], 1<<54)
	if p, _, _ := NewProof(priv, b, c); p != nil {
		t.Fatal("unsolicited feature accepted")
	}
	if !bytes.Equal(NewRevalidate(), []byte("ENGD\x02\x05\x00\x00")) {
		t.Fatal("header changed")
	}
}
func TestPathProofBindings(t *testing.T) {
	priv, key := material()
	var secret Secret
	now := time.Unix(500, 0)
	addr := &net.UDPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 5678}
	h, err := NewHello(key)
	if err != nil {
		t.Fatal(err)
	}
	c := NewChallenge(secret, addr, h, now, 30)
	proof, _, _ := NewProof(priv, h, c)
	changedPort := *addr
	changedPort.Port++
	changedIP := *addr
	changedIP.IP = net.IPv4(192, 0, 2, 2)
	other := secret
	other[0]++
	changedKey := append([]byte(nil), proof...)
	changedKey[header]++
	badSig := append([]byte(nil), proof...)
	badSig[header+32]++
	for _, tc := range []struct {
		addr *net.UDPAddr
		key  Secret
		when time.Time
		p    []byte
	}{
		{&changedPort, secret, now, proof}, {&changedIP, secret, now, proof}, {addr, other, now, proof},
		{addr, secret, now.Add(CookieLifetime + time.Millisecond), proof}, {addr, secret, now, changedKey}, {addr, secret, now, badSig},
	} {
		if _, _, ok := Verify(tc.key, tc.addr, tc.p, tc.when); ok {
			t.Fatal("accepted invalid path proof")
		}
	}
	if p, _, _ := NewProof(priv, extra(h, 0, 2, 0, 0), c); p != nil {
		t.Fatal("changed hello accepted")
	}
	if AcceptReady(NewReady(proof), badSig) {
		t.Fatal("receipt did not bind proof")
	}
}
func TestWireGuardClassification(t *testing.T) {
	for typ, size := range map[byte]int{1: 148, 2: 92, 3: 64, 4: 32} {
		p := make([]byte, size)
		p[0] = typ
		if !Data(p) || Kind(p) != 0 || Data(p[:size-1]) {
			t.Fatal(typ)
		}
		p[1] = 1
		if Data(p) {
			t.Fatal("reserved type")
		}
	}
	reset, _ := hex.DecodeString("454e474402050000")
	if Data(reset) || !IsRevalidate(reset) {
		t.Fatal("control/data mixup")
	}
}

func TestIndependentWireVector(t *testing.T) {
	hello, err := hex.DecodeString("454e47440201004c3b6a27bcceb6a42d62a3a8d02a6f0d73653215771de243a63ac048a18b59da29000102030405060708090a0b0c0d0e0f00000018000000000000000000000000000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	want, err := hex.DecodeString("454e47440202004cd6ef0b2b8393cb34d474aaca205b252c0959f876d2d569645a6f746bd4d93e42000000000000a4100000001e605be945f54c0d025c48c1d7c8bc5a8974b95f43bda5f37a08f74ed78d27490c")
	if err != nil {
		t.Fatal(err)
	}
	addr := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1234}
	got := NewChallenge(Secret{}, addr, hello, time.Unix(42, 0), 30)
	if !bytes.Equal(got, want) {
		t.Fatalf("wire vector changed: %x", got)
	}
}

func TestPathIDNegotiation(t *testing.T) {
	priv, key := material()
	addr := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8123}
	var secret Secret
	id := PathID{7, 9}
	h, err := NewPathHello(key, id)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	c := NewChallenge(secret, addr, h, now, 12)
	p, _, _ := NewProof(priv, h, c)
	if _, _, ok := Verify(secret, addr, p, now); !ok {
		t.Fatal("path proof rejected")
	}
	if got, ok, features := ProofRoute(p); !ok || got != id || features != FastRevalidation {
		t.Fatal("signed path ID missing")
	}
	wrong := append([]byte(nil), c...)
	wrong[len(wrong)-1] ^= 1
	if proof, _, _ := NewProof(priv, h, wrong); proof != nil {
		t.Fatal("accepted a different echoed path ID")
	}
}

func TestMixedFraming(t *testing.T) {
	priv, key := material()
	addr := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8123}
	now := time.Now()
	for _, mixed := range []bool{false, true} {
		hello, _ := NewHello(key)
		want := FastRevalidation
		if mixed {
			hello, _ = NewMixedHello(key)
			want |= MarkedUplinks
		}
		c := NewMixedChallenge(Secret{}, addr, hello, now, 12)
		p, _, got := NewProof(priv, hello, c)
		if _, _, ok := Verify(Secret{}, addr, p, now); !ok || got != want {
			t.Fatalf("mixed=%t selection=%v", mixed, got)
		}
		if _, _, got := ProofRoute(p); got != want {
			t.Fatal("proof does not match negotiated mode")
		}
	}
	for typ, size := range map[byte]int{1: 148, 2: 92, 3: 64, 4: 32} {
		packet := make([]byte, size)
		packet[0], packet[3] = typ, UplinkMarker
		if Data(packet) || !MarkedUplink(packet) || Kind(packet) != 0 || MarkedUplink(packet[:size-1]) {
			t.Fatal(typ)
		}
		packet[1] = 1
		if MarkedUplink(packet) {
			t.Fatal("invalid reserved byte")
		}
	}
}
