package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"github.com/porech/engarde/v2/internal/traffic"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/porech/engarde/v2/internal/protocol"
	log "github.com/sirupsen/logrus"
)

const maxGroups = 256
const maxPaths = 16

// The public listener is IPv4. A value key avoids formatting an IP:port
// string for every WireGuard packet.
type endpoint struct {
	ip   uint32
	port int
}

func endpointOf(a *net.UDPAddr) endpoint {
	return endpoint{binary.BigEndian.Uint32(a.IP.To4()), a.Port}
}

type group struct {
	sent, extra uint64 // First for atomic alignment on 32-bit platforms.
	key         protocol.Key
	backend     *net.UDPConn
	paths       map[endpoint]*path
}

type path struct {
	// Keep this atomic field aligned on 32-bit targets.
	lastReceived int64
	tx, rx       uint64
	addr         *net.UDPAddr
	group        *group
	until        time.Time
}

type relay struct {
	measure      bool
	public       *net.UDPConn
	backend      *net.UDPAddr
	secret       protocol.Secret
	lease        uint32
	writeTimeout time.Duration
	mu           sync.RWMutex
	groups       map[protocol.Key]*group
	paths        map[endpoint]*path
}

func newRelay(public *net.UDPConn, backend *net.UDPAddr, secret protocol.Secret, lease uint32, writeTimeout time.Duration) *relay {
	return &relay{
		public: public, backend: backend, secret: secret, lease: lease, writeTimeout: writeTimeout,
		groups: make(map[protocol.Key]*group), paths: make(map[endpoint]*path),
	}
}

func (r *relay) register(key protocol.Key, addr *net.UDPAddr, until, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	id := endpointOf(addr)
	g := r.groups[key]
	old := r.paths[id]
	if old != nil && old.group == g {
		atomic.StoreInt64(&old.lastReceived, now.Unix())
		if until.After(old.until) {
			old.until = until
		}
		return true
	}
	// The verified cookie binds the address, the new identity and the issue
	// time. All leases on this relay have the same duration, so comparing
	// their deadlines also orders the proofs, independent of delivery order.
	if old != nil && !until.After(old.until) {
		return false
	}
	if g != nil && len(g.paths) >= maxPaths {
		return false
	}
	replacingLastPath := old != nil && len(old.group.paths) == 1
	if g == nil {
		if len(r.groups) >= maxGroups && !replacingLastPath {
			return false
		}
		conn, err := net.DialUDP("udp4", nil, r.backend)
		if err != nil {
			log.WithError(err).Warn("Opening WireGuard socket")
			return false
		}
		g = &group{key: key, backend: conn, paths: make(map[endpoint]*path)}
		r.groups[key] = g
		go r.fromBackend(g)
	}
	// Commit the handoff only after checking capacity and opening the new
	// backend socket. Other paths belonging to the former owner stay live.
	if old != nil {
		delete(old.group.paths, id)
		if replacingLastPath {
			delete(r.groups, old.group.key)
			old.group.backend.Close()
		}
	}
	route := &path{addr: addr, group: g, until: until, lastReceived: now.Unix()}
	g.paths[id] = route
	r.paths[id] = route
	return true
}

func (r *relay) expire(now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for key, g := range r.groups {
		for id, p := range g.paths {
			if !now.Before(p.until) {
				delete(g.paths, id)
				delete(r.paths, id)
			}
		}
		if len(g.paths) == 0 {
			g.backend.Close()
			delete(r.groups, key)
		}
	}
}

type webSocket struct {
	Address string `json:"address"`
	Last    *int64 `json:"last"`
}

func (r *relay) snapshot(now time.Time) []webSocket {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]webSocket, 0, len(r.paths))
	for _, p := range r.paths {
		if now.Before(p.until) {
			age := now.Unix() - atomic.LoadInt64(&p.lastReceived)
			out = append(out, webSocket{Address: p.addr.String(), Last: &age})
		}
	}
	return out
}

func (r *relay) replicationStatus(now time.Time) []traffic.Group {
	r.mu.RLock()
	defer r.mu.RUnlock()
	result := []traffic.Group{}
	for key, g := range r.groups {
		group := traffic.NewGroup(fmt.Sprintf("Incoming %x", key[:8]), atomic.LoadUint64(&g.sent), atomic.LoadUint64(&g.extra))
		for _, p := range g.paths {
			group.AddPath("UDP", p.addr.String(), now.Before(p.until), atomic.LoadUint64(&p.tx), atomic.LoadUint64(&p.rx))
		}
		result = append(result, group)
	}
	traffic.Sort(result)
	return result
}

func (r *relay) send(p []byte, addr *net.UDPAddr) error {
	if r.writeTimeout > 0 {
		r.public.SetWriteDeadline(time.Now().Add(r.writeTimeout))
	}
	_, err := r.public.WriteToUDP(p, addr)
	return err
}

func (r *relay) fromBackend(g *group) {
	buf := make([]byte, 65535)
	for {
		n, err := g.backend.Read(buf)
		if err != nil {
			// A connected UDP socket can report an ICMP error when WireGuard has
			// not started yet. Keep the group alive until its last path expires.
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		if !protocol.Data(buf[:n]) {
			continue
		}
		r.mu.RLock()
		copies := uint64(0)
		for _, p := range g.paths {
			if time.Now().Before(p.until) {
				if err := r.send(buf[:n], p.addr); err == nil && r.measure {
					atomic.AddUint64(&p.tx, 1)
					copies++
				}
			}
		}
		if copies > 0 {
			atomic.AddUint64(&g.sent, 1)
			if copies > 1 {
				atomic.AddUint64(&g.extra, copies-1)
			}
		}
		r.mu.RUnlock()
	}
}

func (r *relay) dispatch(p []byte, addr *net.UDPAddr, now time.Time) {
	if protocol.Data(p) {
		r.mu.RLock()
		route := r.paths[endpointOf(addr)]
		if route != nil && now.Before(route.until) {
			if r.measure {
				atomic.AddUint64(&route.rx, 1)
			}
			atomic.StoreInt64(&route.lastReceived, now.Unix())
			backend := route.group.backend
			r.mu.RUnlock()
			if r.writeTimeout > 0 {
				backend.SetWriteDeadline(now.Add(r.writeTimeout))
			}
			_, _ = backend.Write(p)
			return
		}
		r.mu.RUnlock()
		r.send(protocol.NewRevalidate(), addr)
		return
	}
	switch protocol.Kind(p) {
	case protocol.Hello:
		if challenge := protocol.NewChallenge(r.secret, addr, p, now, r.lease); challenge != nil {
			r.send(challenge, addr)
		}
	case protocol.Proof:
		key, until, ok := protocol.Verify(r.secret, addr, p, now)
		if ok && r.register(key, addr, until, now) {
			r.send(protocol.NewReady(p), addr)
		}
	}
}

func (r *relay) serve() error {
	done := make(chan struct{})
	defer close(done)
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case now := <-ticker.C:
				r.expire(now)
			case <-done:
				return
			}
		}
	}()
	defer func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		for _, g := range r.groups {
			g.paths = nil
			g.backend.Close()
		}
		r.groups = nil
		r.paths = nil
	}()
	buf := make([]byte, 65535)
	for {
		n, addr, err := r.public.ReadFromUDP(buf)
		if err != nil {
			return err
		}
		r.dispatch(buf[:n], addr, time.Now())
	}
}
