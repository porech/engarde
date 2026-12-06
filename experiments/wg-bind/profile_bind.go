package wgbind

import (
	"errors"
	"fmt"
	"strings"
	"sync"

	"golang.zx2c4.com/wireguard/conn"
)

// ProfileBind keeps the profile's public ListenPort available for incoming
// registrations. Each configured remote has its own outbound path group.
// Device serializes Open, Close and SetMark.
type ProfileBind struct {
	platformRoutes
	lifecycle sync.Mutex
	opened    bool
	listener  *Bind
	outgoing  []*Bind
	remotes   map[string]conn.Endpoint
}

func NewProfile(groups [][]string) (*ProfileBind, error) {
	listener, err := New(nil)
	if err != nil {
		return nil, err
	}
	p := &ProfileBind{listener: listener, remotes: make(map[string]conn.Endpoint)}
	for _, group := range groups {
		if len(group) == 0 {
			return nil, errors.New("empty path group")
		}
		b, err := New(group)
		if err != nil {
			return nil, err
		}
		primary, _, _ := strings.Cut(group[0], "@")
		ep, err := b.ParseEndpoint(primary)
		if err != nil {
			return nil, err
		}
		if _, ok := p.remotes[ep.DstToString()]; ok {
			return nil, fmt.Errorf("duplicate primary endpoint %s", primary)
		}
		p.remotes[ep.DstToString()] = ep
		p.outgoing = append(p.outgoing, b)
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
	p.opened = true
	return fns, actual, nil
}

func (p *ProfileBind) Close() error {
	p.lifecycle.Lock()
	defer p.lifecycle.Unlock()
	return p.closeLocked()
}

func (p *ProfileBind) closeLocked() error {
	p.opened = false
	err := p.listener.Close()
	for _, b := range p.outgoing {
		err = errors.Join(err, b.Close())
	}
	return err
}

func (p *ProfileBind) SetMark(mark uint32) error {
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
	if e := p.remotes[s]; e != nil {
		return e, nil
	}
	return nil, fmt.Errorf("endpoint %s is outside the running profile; restart with the updated configuration", s)
}

func (p *ProfileBind) Send(bufs [][]byte, ep conn.Endpoint) error {
	e, ok := ep.(*endpoint)
	if !ok {
		return conn.ErrWrongEndpointType
	}
	return e.owner.Send(bufs, ep)
}
