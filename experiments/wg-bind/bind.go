// Package wgbind attaches Engarde v2 path validation and replication to the
// wireguard-go transport. WireGuard retains ownership of peer authentication,
// encryption and replay protection.
package wgbind

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/porech/engarde/v2/internal/protocol"
	"golang.zx2c4.com/wireguard/conn"
)

const maxPaths = 16
const maxGroups = 256
const leaseSeconds = 12

// endpoint is retained by WireGuard after authentication. The observed remote
// address remains available for WireGuard's cookies and diagnostic output.
// Outbound route selection follows the identity across address changes.
type endpoint struct {
	owner *Bind
	conn.Endpoint
	key protocol.Key
}

func (*endpoint) ClearSrc() {} // Physical source hints are owned by the path.

type transmitter interface {
	Send([][]byte, conn.Endpoint) error
}

type link struct {
	counts     pathCounts
	opened     time.Time
	tx         transmitter
	path       *physical
	last       atomic.Int64
	has4, has6 bool
	id         protocol.PathID
	localPort  uint16
	socket     conn.Bind
	remote     conn.Endpoint
	addr       netip.AddrPort
	end        *endpoint
	validation
}

type validation struct {
	until, renew, retry, proofTime, hint time.Time
	hello, proof                         []byte
	lease                                time.Duration
	features, pendingFeatures            protocol.Capabilities
	probeDelay                           time.Duration
}

// Replicas of one handshake may reach different WireGuard handshake workers
// simultaneously. Admit only the first byte-identical copy in a short window.
// Transport packets use WireGuard's normal authenticated replay handling.
type recentHandshake struct {
	digest [sha256.Size]byte
	at     time.Time
}
type handshakeHistory struct {
	mu      sync.Mutex
	entries [8]recentHandshake
	next    int
}

func (h *handshakeHistory) first(p []byte, now time.Time) bool {
	digest := sha256.Sum256(p)
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, e := range h.entries {
		if digest == e.digest && now.Sub(e.at) < 2*time.Second {
			return false
		}
	}
	h.entries[h.next] = recentHandshake{digest, now}
	h.next = (h.next + 1) % len(h.entries)
	return true
}

type route struct {
	counts pathCounts
	last   atomic.Int64
	group  *groupActivity
	named  bool
	id     protocol.PathID
	end    *endpoint
	until  time.Time
}

type Bind struct {
	// Only profile listeners share their port with native WireGuard. Outbound
	// profile groups have a direct destination on that socket for native peers.
	mixedRemotes map[netip.AddrPort]*endpoint
	native       *nativePeer
	lastReady    time.Time
	measure      bool
	clientGroup  groupActivity
	activity     map[protocol.Key]*groupActivity
	mu           sync.RWMutex
	links        []*link
	key          protocol.Key
	private      ed25519.PrivateKey
	secret       protocol.Secret
	groups       map[protocol.Key]map[netip.AddrPort]*route
	routes       map[netip.AddrPort]*route
	stop, done   chan struct{}
	lease        uint32
	pending      []byte // one locally initiated handshake before the first path is ready
}

var _ conn.Bind = (*Bind)(nil)

// New creates a server for an empty list, or a single-server client with one
// independently routed server IP:port per uplink. An optional @localPort
// provides a fixed UDP source port for OS policy routing to a shared server IP.
func New(servers []string) (*Bind, error) {
	b := &Bind{lease: leaseSeconds, activity: make(map[protocol.Key]*groupActivity)}
	if len(servers) > maxPaths {
		return nil, fmt.Errorf("more than %d paths", maxPaths)
	}
	if len(servers) == 0 {
		if _, err := rand.Read(b.secret[:]); err != nil {
			return nil, err
		}
		b.links = []*link{{socket: conn.NewStdNetBind()}}
	} else {
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return nil, err
		}
		copy(b.key[:], pub)
		b.private = priv
		type destination struct {
			remote    netip.AddrPort
			localPort uint16
		}
		seen := map[destination]bool{}
		for _, spec := range servers {
			s, portText, explicit := strings.Cut(spec, "@")
			addr, err := netip.ParseAddrPort(s)
			if err != nil {
				return nil, err
			}
			var port uint64
			if explicit {
				port, err = strconv.ParseUint(portText, 10, 16)
				if err != nil || port == 0 {
					return nil, fmt.Errorf("invalid local UDP port in %q", spec)
				}
			}
			dest := destination{addr, uint16(port)}
			if seen[dest] {
				return nil, fmt.Errorf("duplicate path %s", spec)
			}
			seen[dest] = true
			l := &link{socket: conn.NewStdNetBind(), addr: addr, localPort: uint16(port)}
			if _, err := rand.Read(l.id[:]); err != nil {
				return nil, err
			}
			l.remote, err = l.socket.ParseEndpoint(s)
			if err != nil {
				return nil, err
			}
			l.end = &endpoint{b, l.remote, b.key}
			b.links = append(b.links, l)
		}
	}
	for _, l := range b.links {
		l.tx = l.socket
	}
	return b, nil
}

func (b *Bind) BatchSize() int { return b.links[0].socket.BatchSize() }
func (b *Bind) ParseEndpoint(s string) (conn.Endpoint, error) {
	addr, err := netip.ParseAddrPort(s)
	if err != nil {
		return nil, err
	}
	for _, l := range b.links {
		if l.end != nil && addr == l.addr {
			return l.end, nil
		}
	}
	return nil, fmt.Errorf("unknown Engarde endpoint %s (server learns endpoints from clients)", s)
}

func (b *Bind) Open(port uint16) ([]conn.ReceiveFunc, uint16, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stop != nil {
		return nil, 0, conn.ErrBindAlreadyOpen
	}
	var fns []conn.ReceiveFunc
	var actual uint16
	for i, l := range b.links {
		p := l.localPort
		if i == 0 && p != 0 && port != 0 && port != p {
			return nil, 0, fmt.Errorf("first path port %d conflicts with WireGuard listen port %d", p, port)
		}
		if i == 0 && p == 0 {
			p = port
		}
		r, n, err := l.socket.Open(p)
		if err != nil {
			for _, prev := range b.links[:i] {
				prev.socket.Close()
			}
			return nil, 0, err
		}
		if i == 0 {
			actual = n
		}
		l.has4, l.has6 = false, false
		for _, recv := range r {
			switch recv.PrettyName() {
			case "v4":
				l.has4 = true
			case "v6":
				l.has6 = true
			}
			fns = append(fns, b.receiver(l, recv))
		}
		if custom, ok := l.socket.(*configuredListener); ok {
			l.has4 = custom.addr.IP == nil || custom.addr.IP.To4() != nil
			l.has6 = !l.has4
		}
	}
	b.activity = make(map[protocol.Key]*groupActivity)
	b.groups = make(map[protocol.Key]map[netip.AddrPort]*route)
	b.routes = make(map[netip.AddrPort]*route)
	b.stop = make(chan struct{})
	b.done = make(chan struct{})
	go b.maintain(b.stop, b.done)
	return fns, actual, nil
}

// WireGuard serializes Open, Close and SetMark.
func (b *Bind) Close() error {
	b.mu.Lock()
	stop, done := b.stop, b.done
	if stop == nil {
		b.mu.Unlock()
		return nil
	}
	close(stop)
	b.stop = nil
	b.pending = nil
	b.mu.Unlock()
	var err error
	for _, l := range b.links {
		err = errors.Join(err, l.socket.Close())
	}
	<-done
	b.mu.Lock()
	for _, l := range b.links {
		l.validation = validation{}
	}
	b.mu.Unlock()
	return err
}

func (b *Bind) SetMark(mark uint32) error {
	for _, l := range b.links {
		if err := l.socket.SetMark(mark); err != nil {
			return err
		}
	}
	return nil
}

// Only uplinks need a wire discriminator. Downlinks arrive on the path socket
// that sent the proof. WireGuard owns each batch exclusively during Send.
func sendUplink(l *link, bufs [][]byte) error {
	if l.features&protocol.MarkedUplinks != 0 {
		for _, p := range bufs {
			if !protocol.Data(p) {
				return errors.New("invalid WireGuard uplink")
			}
		}
		for _, p := range bufs {
			p[3] = protocol.UplinkMarker
		}
		defer func() {
			for _, p := range bufs {
				p[3] = 0
			}
		}()
	}
	return l.tx.Send(bufs, l.remote)
}

func (b *Bind) sendLocked(bufs [][]byte, e *endpoint, now time.Time) (sent, usable bool, err error) {
	copies := 0
	record := func(x error, counts *pathCounts) {
		usable = true
		if x != nil {
			err = x
		} else {
			sent = true
			if b.measure {
				counts.tx.Add(uint64(len(bufs)))
				copies++
			}
		}
	}
	if b.private != nil {
		if b.native != nil && b.lastReady.IsZero() {
			return
		}
		for _, l := range b.links {
			if now.Before(l.until) && (l.path == nil || !l.path.failed.Load()) {
				record(sendUplink(l, bufs), &l.counts)
			}
		}
	} else {
		for _, r := range b.groups[e.key] {
			if now.Before(r.until) {
				record(b.links[0].tx.Send(bufs, r.end.Endpoint), &r.counts)
			}
		}
	}
	if copies > 0 {
		group := &b.clientGroup
		if b.private == nil {
			group = b.activity[e.key]
		}
		group.sent.Add(uint64(len(bufs)))
		if copies > 1 {
			group.extraCopies.Add(uint64(copies-1) * uint64(len(bufs)))
		}
	}
	return
}

func (b *Bind) Send(bufs [][]byte, ep conn.Endpoint) error {
	e, ok := ep.(*endpoint)
	if !ok {
		return conn.ErrWrongEndpointType
	}

	b.mu.RLock()
	if b.stop == nil {
		b.mu.RUnlock()
		return net.ErrClosed
	}
	now := time.Now()
	if b.native != nil && len(bufs) == 1 {
		b.native.sessions.record(bufs[0], now)
	}
	sent, usable, err := b.sendLocked(bufs, e, now)
	if !usable && b.native != nil {
		defer b.mu.RUnlock()
		return b.native.send(bufs, b.links)
	}
	b.mu.RUnlock()
	if sent {
		return nil
	}
	if usable {
		return err
	}
	// Keep only the initial WG initiation during registration. Never queue data.
	if b.private != nil && len(bufs) == 1 && len(bufs[0]) == 148 && bufs[0][0] == 1 {
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.stop == nil {
			return net.ErrClosed
		}
		if sent, usable, err = b.sendLocked(bufs, e, time.Now()); sent {
			return nil
		} else if usable {
			return err
		}
		b.pending = append(b.pending[:0], bufs[0]...)
	}
	return nil
}

func (b *Bind) receiver(l *link, recv conn.ReceiveFunc) conn.ReceiveFunc {
	return func(bufs [][]byte, sizes []int, eps []conn.Endpoint) (int, error) {
		n, err := recv(bufs, sizes, eps)
		if err != nil {
			return n, err
		}
		now := time.Now()
		b.mu.RLock()
		for i := 0; i < n; i++ {
			if sizes[i] == 0 {
				continue
			}
			p := bufs[i][:sizes[i]]
			physical := eps[i].(*conn.StdNetEndpoint)
			addr := physical.AddrPort
			if b.private != nil && addr != l.addr {
				sizes[i] = 0
				continue
			}
			data := protocol.Data(p)
			if b.mixedRemotes != nil {
				// A native packet stays point-to-point even if NAT reused a
				// tuple that still has a live Engarde lease.
				if data {
					if configured := b.mixedRemotes[addr]; configured != nil && configured.owner.native.sessions.matches(p, now) {
						eps[i] = configured
					}
					continue
				}
				data = protocol.MarkedUplink(p)
			}
			if data {
				if b.private != nil {
					if now.Before(l.until) || (b.native != nil && b.native.pinned) {
						if b.measure && now.Before(l.until) {
							l.counts.rx.Add(1)
						}
						if p[0] != 4 && !b.clientGroup.first(p, now) {
							sizes[i] = 0
							continue
						}
						if l.path != nil {
							l.last.Store(now.Unix())
						}
						eps[i] = l.end
						continue
					}
				} else if r := b.routes[addr]; r != nil && now.Before(r.until) {
					if b.mixedRemotes != nil {
						p[3] = 0
					}
					if b.measure {
						r.counts.rx.Add(1)
					}
					if p[0] != 4 && !r.group.first(p, now) {
						sizes[i] = 0
						continue
					}
					r.last.Store(now.Unix())
					eps[i] = r.end
					continue
				}
			}
			sizes[i] = 0
			b.mu.RUnlock()
			b.control(l, physical, p, now)
			b.mu.RLock()
		}
		b.mu.RUnlock()
		return n, nil
	}
}

func sendControl(l *link, ep conn.Endpoint, p []byte) {
	if len(p) > 0 {
		_ = l.tx.Send([][]byte{p}, ep)
	}
}

func (b *Bind) control(l *link, ep *conn.StdNetEndpoint, p []byte, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stop == nil || (l.path != nil && l.path.failed.Load()) {
		return
	}
	if b.private == nil {
		addr := net.UDPAddrFromAddrPort(ep.AddrPort)
		switch protocol.Kind(p) {
		case protocol.Hello:
			challenge := protocol.NewChallenge
			if b.mixedRemotes != nil {
				challenge = protocol.NewMixedChallenge
			}
			sendControl(l, ep, challenge(b.secret, addr, p, now, b.lease))
		case protocol.Proof:
			key, until, ok := protocol.Verify(b.secret, addr, p, now)
			if !ok {
				return
			}
			id, known, selected := protocol.ProofRoute(p)
			// Older v2 clients can send native packets after READY. On a
			// shared listener only marked traffic gets a redundant reply.
			nativeOnly := b.mixedRemotes != nil && selected&protocol.MarkedUplinks == 0
			if nativeOnly || b.register(ep, key, id, known, until) {
				sendControl(l, ep, protocol.NewReady(p))
			}
		default:
			if protocol.Data(p) || (b.mixedRemotes != nil && protocol.MarkedUplink(p)) {
				sendControl(l, ep, protocol.NewRevalidate())
			}
		}
		return
	}
	switch protocol.Kind(p) {
	case protocol.Challenge:
		if l.proof != nil {
			return
		}
		proof, lease, features := protocol.NewProof(b.private, l.hello, p)
		if proof != nil {
			l.proof, l.lease, l.pendingFeatures, l.proofTime = proof, lease, features, now
			l.retry = now.Add(time.Second)
			sendControl(l, l.remote, proof)
		}
	case protocol.Ready:
		if protocol.AcceptReady(p, l.proof) {
			if b.native != nil && now.Sub(b.lastReady) >= time.Minute {
				for _, other := range b.links {
					if other != l && other.proof == nil {
						other.retry = time.Time{}
					}
				}
			}
			b.lastReady = now
			l.probeDelay = 0
			l.features = l.pendingFeatures
			l.until = l.proofTime.Add(l.lease)
			l.renew = l.proofTime.Add(l.lease / 2)
			l.hello, l.proof = nil, nil
			if b.pending != nil && now.Before(l.until) {
				if sendUplink(l, [][]byte{b.pending}) == nil {
					b.pending = nil
				}
			}
		}
	case protocol.Revalidate:
		if l.features&protocol.FastRevalidation != 0 && protocol.IsRevalidate(p) && l.hello == nil && !now.Before(l.hint) {
			l.renew, l.retry = time.Time{}, time.Time{}
			l.hint = now.Add(time.Second)
			b.tick(l, now)
		}
	}
}

func (b *Bind) remove(addr netip.AddrPort, r *route) {
	g := b.groups[r.end.key]
	delete(g, addr)
	delete(b.routes, addr)
	if len(g) == 0 {
		delete(b.groups, r.end.key)
		delete(b.activity, r.end.key)
	}
}

func (b *Bind) register(ep *conn.StdNetEndpoint, key protocol.Key, id protocol.PathID, named bool, until time.Time) bool {
	addr := ep.AddrPort
	old := b.routes[addr]
	if old != nil && old.end.key == key && old.named == named && old.id == id {
		if until.After(old.until) {
			old.until = until
			old.end = &endpoint{b, ep, key}
		}
		return true
	}
	if old != nil && !until.After(old.until) {
		return false
	}
	g := b.groups[key]
	var previous *route
	for _, r := range g {
		if named && r.named && r.id == id {
			previous = r
			break
		}
	}
	if previous != nil && !until.After(previous.until) {
		return false
	}
	if len(g) >= maxPaths && previous == nil && (old == nil || old.end.key != key) {
		return false
	}
	if g == nil && len(b.groups) >= maxGroups && (old == nil || len(b.groups[old.end.key]) > 1) {
		return false
	}
	if previous != nil {
		b.remove(previous.end.Endpoint.(*conn.StdNetEndpoint).AddrPort, previous)
	}
	if old != nil {
		b.remove(addr, old)
	}
	g = b.groups[key]
	if g == nil {
		g = make(map[netip.AddrPort]*route)
		b.groups[key] = g
		b.activity[key] = new(groupActivity)
	}
	r := &route{group: b.activity[key], named: named, id: id, end: &endpoint{b, ep, key}, until: until}
	g[addr] = r
	b.routes[addr] = r
	return true
}

func (b *Bind) tick(l *link, now time.Time) {
	if now.Before(l.renew) || now.Before(l.retry) {
		return
	}
	delay := time.Second
	if !l.opened.IsZero() && now.Sub(l.opened) < 2*time.Second && l.until.IsZero() {
		delay = 250 * time.Millisecond
	}
	if b.native != nil && now.Sub(b.lastReady) >= time.Minute && l.proof == nil {
		if l.probeDelay == 0 {
			l.probeDelay = time.Second
		} else {
			l.probeDelay = min(2*l.probeDelay, time.Minute)
		}
		delay = l.probeDelay
	}
	l.retry = now.Add(delay)
	if l.hello == nil {
		var err error
		l.hello, err = protocol.NewPathHello(b.key, l.id)
		if err != nil {
			return
		}
	}
	if l.proof != nil && now.Sub(l.proofTime) < protocol.CookieLifetime && now.Sub(l.proofTime) < l.lease/2 {
		sendControl(l, l.remote, l.proof)
		return
	}
	l.proof = nil
	sendControl(l, l.remote, l.hello)
}

func (b *Bind) maintain(stop, done chan struct{}) {
	defer close(done)
	timer := time.NewTicker(250 * time.Millisecond)
	defer timer.Stop()
	for {
		b.mu.Lock()
		now := time.Now()
		if b.stop != nil {
			if b.private != nil {
				for _, l := range b.links {
					b.tick(l, now)
				}
			} else {
				for a, r := range b.routes {
					if !now.Before(r.until) {
						b.remove(a, r)
					}
				}
			}
		}
		b.mu.Unlock()
		select {
		case <-stop:
			return
		case <-timer.C:
		}
	}
}
