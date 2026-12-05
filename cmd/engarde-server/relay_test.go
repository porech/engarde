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

func socket(t *testing.T) *net.UDPConn {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}
func send(t *testing.T, c *net.UDPConn, dst *net.UDPAddr, p []byte) {
	t.Helper()
	if _, err := c.WriteToUDP(p, dst); err != nil {
		t.Fatal(err)
	}
}
func read(t *testing.T, c *net.UDPConn) ([]byte, *net.UDPAddr) {
	t.Helper()
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	b := make([]byte, 65535)
	n, src, err := c.ReadFromUDP(b)
	if err != nil {
		t.Fatal(err)
	}
	return b[:n], src
}
func quiet(t *testing.T, c *net.UDPConn) {
	t.Helper()
	c.SetReadDeadline(time.Now().Add(40 * time.Millisecond))
	var b [1]byte
	_, _, err := c.ReadFromUDP(b[:])
	e, ok := err.(net.Error)
	if !ok || !e.Timeout() {
		t.Fatalf("expected silence, got %v", err)
	}
}
func join(t *testing.T, c *net.UDPConn, server *net.UDPAddr, priv ed25519.PrivateKey) {
	t.Helper()
	var key protocol.Key
	copy(key[:], priv[32:])
	hello, err := protocol.NewHello(key)
	if err != nil {
		t.Fatal(err)
	}
	send(t, c, server, hello)
	challenge, _ := read(t, c)
	proof, _, _ := protocol.NewProof(priv, hello, challenge)
	if proof == nil {
		t.Fatal("missing challenge")
	}
	send(t, c, server, proof)
	ack, _ := read(t, c)
	if !protocol.AcceptReady(ack, proof) {
		t.Fatal("missing ready")
	}
}
func TestMultiClientRoutingAndExpiry(t *testing.T) {
	front, backend := socket(t), socket(t)
	server := front.LocalAddr().(*net.UDPAddr)
	r := newRelay(front, backend.LocalAddr().(*net.UDPAddr), protocol.Secret{}, 30, 0)
	done := make(chan error, 1)
	go func() { done <- r.serve() }()
	t.Cleanup(func() { front.Close(); <-done })
	a, b, other, unknown := socket(t), socket(t), socket(t), socket(t)
	_, alice, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_, bob, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	data := make([]byte, 2048)
	data[0] = 4
	data[2047] = 7
	send(t, unknown, server, data)
	notice, _ := read(t, unknown)
	if !protocol.IsRevalidate(notice) || len(notice) > len(data) || len(r.snapshot(time.Now())) != 0 {
		t.Fatal("unvalidated endpoint admitted")
	}
	quiet(t, backend)
	join(t, a, server, alice)
	join(t, other, server, bob)
	send(t, a, server, data)
	got, aliceEndpoint := read(t, backend)
	if !bytes.Equal(data, got) {
		t.Fatal("payload changed")
	}
	send(t, other, server, data)
	_, bobEndpoint := read(t, backend)
	if bobEndpoint.Port == aliceEndpoint.Port {
		t.Fatal("shared backend socket")
	}
	// Add a new NAT port without a WireGuard handshake or the old path's help.
	join(t, b, server, alice)
	send(t, b, server, data)
	_, newEndpoint := read(t, backend)
	if newEndpoint.String() != aliceEndpoint.String() {
		t.Fatal("lost the backend endpoint")
	}
	send(t, backend, aliceEndpoint, data)
	for _, c := range []*net.UDPConn{a, b} {
		out, _ := read(t, c)
		if !bytes.Equal(data, out) {
			t.Fatal("downlink changed")
		}
	}
	quiet(t, other)
	quiet(t, unknown)
	send(t, backend, bobEndpoint, data)
	out, _ := read(t, other)
	if !bytes.Equal(out, data) {
		t.Fatal("wrong return peer")
	}
	quiet(t, a)
	r.expire(time.Now().Add(time.Minute))
	if len(r.snapshot(time.Now())) != 0 {
		t.Fatal("paths survived expiry")
	}
	send(t, b, server, data)
	notice, _ = read(t, b)
	if !protocol.IsRevalidate(notice) {
		t.Fatal("expired path accepted")
	}
}

func TestRegistrationLimits(t *testing.T) {
	backend := socket(t)
	r := newRelay(socket(t), backend.LocalAddr().(*net.UDPAddr), protocol.Secret{}, 30, 0)
	now := time.Now()
	until := now.Add(30 * time.Second)
	defer r.expire(until)
	key := protocol.Key{1}
	addr := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 10000}
	for i := 0; i < maxPaths; i++ {
		pathAddr := *addr
		pathAddr.Port += i
		if !r.register(key, &pathAddr, until, now) {
			t.Fatal("valid path refused")
		}
	}
	if r.register(key, &net.UDPAddr{IP: addr.IP, Port: 20000}, until, now) {
		t.Fatal("path limit exceeded")
	}
	if !r.register(key, addr, until, now) {
		t.Fatal("full group cannot renew")
	}
	if r.register(protocol.Key{2}, addr, until, now) {
		t.Fatal("overwrote a live endpoint")
	}
	// Fill the registry without opening one OS socket per synthetic group.
	for i := 1; len(r.groups) < maxGroups; i++ {
		r.groups[protocol.Key{0, byte(i)}] = r.groups[key]
	}
	if r.register(protocol.Key{2}, &net.UDPAddr{IP: addr.IP, Port: 20000}, until, now) {
		t.Fatal("group limit exceeded")
	}
	for k := range r.groups {
		if k != key {
			delete(r.groups, k)
		}
	}
}
