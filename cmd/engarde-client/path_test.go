package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"testing"
	"time"

	"github.com/porech/engarde/v2/internal/protocol"
)

func TestPathLifecycle(t *testing.T) {
	oldManager := clConfig.WebManager.ListenAddr
	clConfig.WebManager.ListenAddr = "127.0.0.1:9001"
	t.Cleanup(func() { clConfig.WebManager.ListenAddr = oldManager })
	beforeSent, beforeExtra := packetsSent, extraCopies
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	identity = priv
	copy(publicID[:], pub)
	local := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}
	client, err := net.ListenUDP("udp4", local)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	server, err := net.ListenUDP("udp4", local)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	next := func() []byte {
		t.Helper()
		buf := make([]byte, 1500)
		server.SetReadDeadline(time.Now().Add(time.Second))
		n, _, err := server.ReadFromUDP(buf)
		if err != nil {
			t.Fatal(err)
		}
		return buf[:n]
	}
	r := sendingRoutine{SrcSock: client, DstAddr: server.LocalAddr().(*net.UDPAddr)}
	now := time.Now()
	const lease = 30 * time.Second
	if err := r.tick(now); err != nil {
		t.Fatal(err)
	}
	hello := next()
	// A v1 responder can echo or send raw WireGuard. Neither starts forwarding.
	r.control(hello, now)
	raw := make([]byte, 148)
	raw[0] = 1
	r.control(raw, now)
	if !r.validation.until.IsZero() {
		t.Fatal("enabled data without READY")
	}
	if err := r.tick(now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(next(), hello) {
		t.Fatal("lost HELLO not retried")
	}
	challenge := protocol.NewChallenge(protocol.Secret{}, client.LocalAddr().(*net.UDPAddr), hello, now, 30)
	if err := r.control(challenge, now); err != nil {
		t.Fatal(err)
	}
	proof := next()
	if err := r.tick(now.Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(next(), proof) {
		t.Fatal("lost READY not retried")
	}
	pending = raw
	if err := r.control(protocol.NewReady(proof), now); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, next()) || pending != nil || !r.validation.until.Equal(now.Add(lease)) {
		t.Fatal("buffered packet or lease lost")
	}
	if err := r.tick(now.Add(lease / 2)); err != nil {
		t.Fatal(err)
	}
	renew := next()
	if bytes.Equal(renew, hello) || !r.validation.until.After(now.Add(lease/2)) {
		t.Fatal("renewal interrupted forwarding")
	}
	challenge = protocol.NewChallenge(protocol.Secret{}, client.LocalAddr().(*net.UDPAddr), renew, now.Add(lease/2), 30)
	r.control(challenge, now.Add(lease/2))
	proof = next()
	r.control(protocol.NewReady(proof), now.Add(lease/2))
	if err := r.control(protocol.NewRevalidate(), now.Add(16*time.Second)); err != nil {
		t.Fatal(err)
	}
	if protocol.Kind(next()) != protocol.Hello || !r.validation.until.After(now.Add(16*time.Second)) {
		t.Fatal("NAT change did not start revalidation")
	}
	if r.tx != 1 || packetsSent-beforeSent != 1 || extraCopies != beforeExtra {
		t.Fatal("buffered datagram should count once and renewals should not count")
	}

}
