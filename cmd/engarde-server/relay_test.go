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
	r.measure = true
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
	groups := r.replicationStatus(time.Now())
	if len(groups) != 2 {
		t.Fatalf("got %d transport groups", len(groups))
	}
	for _, g := range groups {
		if g.Sent != 1 || g.ExtraCopies != uint64(g.Validated-1) {
			t.Fatalf("unexpected replication counters: %+v", g)
		}
		for _, p := range g.Paths {
			if p.TX != 1 || p.RX != 1 {
				t.Fatalf("unexpected path counters: %+v", p)
			}
		}
	}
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
		t.Fatal("equal-age proof replaced the current owner")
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

// A process restart creates a new client key. A NAT can keep the public
// tuple unchanged while the old client's lease still has time to run.
func TestRestartOnSameNATMapping(t *testing.T) {
	backend := socket(t)
	r := newRelay(socket(t), backend.LocalAddr().(*net.UDPAddr), protocol.Secret{}, 30, 0)
	now := time.Now()
	defer r.expire(now.Add(time.Minute))
	restarted, untouched := socket(t), socket(t)
	addr := restarted.LocalAddr().(*net.UDPAddr)
	backup := untouched.LocalAddr().(*net.UDPAddr)
	oldKey, newKey := protocol.Key{1}, protocol.Key{2}
	first := now.Add(30 * time.Second)
	newer := first.Add(time.Second)
	if !r.register(oldKey, addr, first, now) || !r.register(oldKey, backup, first, now) {
		t.Fatal("initial registration failed")
	}
	old := r.groups[oldKey]
	if !r.register(newKey, addr, newer, now.Add(time.Second)) {
		t.Fatal("fresh validation blocked by previous lease")
	}
	current := r.groups[newKey]
	if current.backend.LocalAddr().String() == old.backend.LocalAddr().String() || len(old.paths) != 1 || old.paths[endpointOf(backup)] == nil {
		t.Fatal("restart mixed the backend socket or the other uplink")
	}
	for _, stale := range []time.Time{first, newer} {
		if r.register(oldKey, addr, stale, now.Add(2*time.Second)) {
			t.Fatal("delayed proof reclaimed the moved endpoint")
		}
	}
	data := make([]byte, 32)
	data[0] = 4
	send(t, backend, old.backend.LocalAddr().(*net.UDPAddr), data)
	if got, _ := read(t, untouched); !bytes.Equal(got, data) {
		t.Fatal("remaining path lost return traffic")
	}
	quiet(t, restarted)
	send(t, backend, current.backend.LocalAddr().(*net.UDPAddr), data)
	if got, _ := read(t, restarted); !bytes.Equal(got, data) {
		t.Fatal("new owner lost return traffic")
	}
	quiet(t, untouched)
	if !r.register(newKey, backup, newer, now.Add(time.Second)) {
		t.Fatal("second path did not follow restarted client")
	}
	if len(r.groups) != 1 || len(current.paths) != 2 || len(old.paths) != 0 {
		t.Fatal("orphan socket or lost path")
	}
}

func TestFullTargetGroupLeavesCurrentPathIntact(t *testing.T) {
	backend := socket(t)
	r := newRelay(socket(t), backend.LocalAddr().(*net.UDPAddr), protocol.Secret{}, 30, 0)
	now := time.Now()
	defer r.expire(now.Add(time.Minute))
	full, current := protocol.Key{1}, protocol.Key{2}
	for i := 0; i < maxPaths; i++ {
		addr := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 10000 + i}
		if !r.register(full, addr, now.Add(30*time.Second), now) {
			t.Fatal("setup failed")
		}
	}
	addr := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 20000}
	if !r.register(current, addr, now.Add(30*time.Second), now) {
		t.Fatal("setup failed")
	}
	if r.register(full, addr, now.Add(31*time.Second), now.Add(time.Second)) {
		t.Fatal("overfilled target group")
	}
	if r.paths[endpointOf(addr)].group != r.groups[current] || len(r.groups[current].paths) != 1 {
		t.Fatal("failed handoff detached the current owner")
	}
}
