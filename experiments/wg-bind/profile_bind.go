package wgbind

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
)

// Keep native responses associated with an outgoing profile peer only for
// handshakes sent by that group. A different peer roaming onto the same
// address must keep its own point-to-point return endpoint. WireGuard verifies
// every message before adopting the endpoint. No inbound packet creates state.
type localSessions struct {
	next  atomic.Uint32
	slots [3]atomic.Uint64
}

func (s *localSessions) record(p []byte, now time.Time) {
	if !((len(p) == device.MessageInitiationSize && p[0] == device.MessageInitiationType) || (len(p) == device.MessageResponseSize && p[0] == device.MessageResponseType)) {
		return
	}
	index := binary.LittleEndian.Uint32(p[4:8])
	slot := s.next.Add(1) % uint32(len(s.slots))
	s.slots[slot].Store(uint64(uint32(now.Unix()))<<32 | uint64(index))
}

func (s *localSessions) matches(p []byte, now time.Time) bool {
	var index uint32
	switch p[0] {
	case device.MessageResponseType:
		index = binary.LittleEndian.Uint32(p[8:12])
	case device.MessageTransportType:
		index = binary.LittleEndian.Uint32(p[4:8])
	default:
		return false
	}
	for i := range s.slots {
		entry := s.slots[i].Load()
		if entry != 0 && uint32(entry) == index && uint32(now.Unix())-uint32(entry>>32) <= uint32(device.RejectAfterTime/time.Second) {
			return true
		}
	}
	return false
}

type nativePeer struct {
	socket   transmitter
	remote   conn.Endpoint
	pinned   bool
	sessions localSessions
}

func (n *nativePeer) send(bufs [][]byte, links []*link) error {
	var err error
	if !n.pinned {
		return n.socket.Send(bufs, n.remote)
	}
	// Respect explicit paths, exclusions and migration destination overrides.
	// Try another permitted socket only if the previous write failed.
	for _, l := range links {
		if l.path != nil && l.path.failed.Load() {
			continue
		}
		if err = l.tx.Send(bufs, l.remote); err == nil {
			break
		}
	}
	return err
}

// ProfileBind keeps the profile's public ListenPort available for incoming
// registrations. Each configured remote has its own outbound path group.
// Device serializes Open, Close and SetMark.
type ProfileBind struct {
	port uint16
	platformRoutes
	discovery *discovery
	lifecycle sync.Mutex
	opened    bool
	listener  *Bind
	outgoing  []*Bind
	remotes   map[netip.AddrPort]*endpoint
	shared    map[netip.AddrPort]bool
}

func NewProfile(groups [][]string) (*ProfileBind, error) {
	return newProfile(groups, nil)
}

func newProfile(groups [][]string, discovery *discovery) (*ProfileBind, error) {
	listener, err := New(nil)
	if err != nil {
		return nil, err
	}
	p := &ProfileBind{discovery: discovery, listener: listener, remotes: make(map[netip.AddrPort]*endpoint)}
	listener.mixedRemotes = p.remotes
	p.shared = make(map[netip.AddrPort]bool)
	count := make(map[netip.AddrPort]int)
	primaries := make([]netip.AddrPort, len(groups))
	for i, group := range groups {
		if len(group) == 0 {
			return nil, errors.New("empty path group")
		}
		primary, _, _ := strings.Cut(group[0], "@")
		addr, err := netip.ParseAddrPort(primary)
		if err != nil {
			return nil, err
		}
		primaries[i] = addr
		count[addr]++
	}
	for i, group := range groups {
		addr := primaries[i]
		if count[addr] > 1 {
			if len(group) != 1 {
				return nil, fmt.Errorf("ambiguous path group for shared endpoint %s", addr)
			}
			p.shared[addr] = true
			continue
		}
		b, err := New(group)
		if err != nil {
			return nil, err
		}
		b.native = &nativePeer{
			socket: listener.links[0].tx,
			remote: b.links[0].remote,
			pinned: len(group) > 1 || b.links[0].localPort != 0,
		}
		p.remotes[addr] = b.links[0].end
		if discovery != nil && len(group) == 1 && !b.native.pinned {
			b.links = nil
			discovery.groups = append(discovery.groups, &remoteGroup{bind: b, primary: addr.String()})
		} else {
			p.outgoing = append(p.outgoing, b)
		}
	}
	return p, nil
}

func (p *ProfileBind) Open(port uint16) ([]conn.ReceiveFunc, uint16, error) {
	p.lifecycle.Lock()
	defer p.lifecycle.Unlock()
	fns, actual, err := p.listener.Open(port)
	if err != nil {
		return nil, 0, err
	}
	for _, b := range p.outgoing {
		f, _, err := b.Open(0)
		if err != nil {
			p.closeLocked()
			return nil, 0, err
		}
		fns = append(fns, f...)
	}
	if err := p.applyRoutes(); err != nil {
		p.closeLocked()
		return nil, 0, err
	}
	if p.discovery != nil && len(p.discovery.groups) > 0 {
		recv, err := p.discovery.open()
		if err != nil {
			p.closeLocked()
			return nil, 0, err
		}
		fns = append(fns, recv)
	}
	p.port = actual
	p.opened = true
	return fns, actual, nil
}

func (p *ProfileBind) Close() error {
	p.lifecycle.Lock()
	defer p.lifecycle.Unlock()
	return p.closeLocked()
}

func (p *ProfileBind) closeLocked() error {
	if p.discovery != nil {
		p.discovery.close()
	}
	p.opened = false
	err := p.listener.Close()
	for _, b := range p.outgoing {
		err = errors.Join(err, b.Close())
	}
	return err
}

func (p *ProfileBind) SetMark(mark uint32) error {
	p.lifecycle.Lock()
	defer p.lifecycle.Unlock()
	if p.discovery != nil {
		if err := p.discovery.setMark(mark); err != nil {
			return err
		}
	}
	if err := p.listener.SetMark(mark); err != nil {
		return err
	}
	for _, b := range p.outgoing {
		if err := b.SetMark(mark); err != nil {
			return err
		}
	}
	return nil
}

func (p *ProfileBind) BatchSize() int { return p.listener.BatchSize() }
func (p *ProfileBind) ParseEndpoint(s string) (conn.Endpoint, error) {
	addr, err := netip.ParseAddrPort(s)
	if err != nil {
		return nil, err
	}
	if p.shared[addr] {
		return p.listener.links[0].socket.ParseEndpoint(s)
	}
	if e := p.remotes[addr]; e != nil {
		return e, nil
	}
	return nil, fmt.Errorf("endpoint %s is outside the running profile; restart with the updated configuration", s)
}

func (p *ProfileBind) Send(bufs [][]byte, ep conn.Endpoint) error {
	switch e := ep.(type) {
	case *endpoint:
		return e.owner.Send(bufs, e)
	case *conn.StdNetEndpoint:
		return p.listener.links[0].tx.Send(bufs, e)
	default:
		return conn.ErrWrongEndpointType
	}
}

// OuterAddresses lists the actual transport destinations needed by the macOS
// default-route monitor, including YAML overrides resolved by this Bind.
func (p *ProfileBind) OuterAddresses() []string {
	var result []string
	for addr := range p.shared {
		result = append(result, addr.String())
	}
	for _, b := range p.outgoing {
		for _, l := range b.links {
			result = append(result, l.addr.String())
		}
	}
	if p.discovery != nil {
		p.discovery.mu.Lock()
		defer p.discovery.mu.Unlock()
		for _, g := range p.discovery.groups {
			if g.destination.addr.IsValid() {
				result = append(result, g.destination.addr.String())
			}
			for _, addr := range g.overrides {
				if addr.addr.IsValid() {
					result = append(result, addr.addr.String())
				}
			}
		}
	}
	return result
}
