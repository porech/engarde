package wgbind

import (
	"fmt"
	"net"
	"net/netip"
	"sync"
	"time"

	"golang.org/x/net/ipv4"
	"golang.zx2c4.com/wireguard/conn"
)

// A v1 server YAML can restrict the public UDP listener to a specific local
// address and set a per-write deadline. Normal WG profiles use StdNetBind.
type configuredListener struct {
	addr      *net.UDPAddr
	timeout   time.Duration
	mu        sync.Mutex
	blackhole bool
	udp       *net.UDPConn
	batch     batchSocket
	tx        writeBatch
}

func (s *configuredListener) Open(port uint16) ([]conn.ReceiveFunc, uint16, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.udp != nil {
		return nil, 0, conn.ErrBindAlreadyOpen
	}
	a := *s.addr
	if a.Port == 0 {
		a.Port = int(port)
	}
	family := "udp4"
	if a.IP != nil && a.IP.To4() == nil {
		family = "udp6"
	}
	c, err := net.ListenUDP(family, &a)
	if err != nil {
		return nil, 0, err
	}
	s.udp = c
	batch := packetBatch(c, family == "udp4")
	s.batch = batch
	s.blackhole = false
	var msgs []ipv4.Message
	read := func(bufs [][]byte, sizes []int, eps []conn.Endpoint) (int, error) {
		if batch != nil {
			if len(msgs) != len(bufs) {
				msgs = make([]ipv4.Message, len(bufs))
			}
			for i := range bufs {
				msgs[i].Buffers = bufs[i : i+1]
			}
			n, err := batch.ReadBatch(msgs, 0)
			if err != nil {
				return 0, err
			}
			for i := 0; i < n; i++ {
				a := msgs[i].Addr.(*net.UDPAddr).AddrPort()
				sizes[i] = msgs[i].N
				eps[i] = &conn.StdNetEndpoint{AddrPort: netip.AddrPortFrom(a.Addr().Unmap(), a.Port())}
			}
			return n, nil
		}
		n, src, err := c.ReadFromUDPAddrPort(bufs[0])
		if err != nil {
			return 0, err
		}
		sizes[0] = n
		eps[0] = &conn.StdNetEndpoint{AddrPort: netip.AddrPortFrom(src.Addr().Unmap(), src.Port())}
		return 1, nil
	}
	return []conn.ReceiveFunc{read}, uint16(c.LocalAddr().(*net.UDPAddr).Port), nil
}

func (s *configuredListener) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.udp == nil {
		return nil
	}
	err := s.udp.Close()
	s.udp = nil
	return err
}

func (s *configuredListener) SetMark(mark uint32) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.udp == nil {
		return nil
	}
	raw, e := s.udp.SyscallConn()
	if e != nil {
		return e
	}
	return markSocket(raw, mark)
}

func (s *configuredListener) Send(bufs [][]byte, ep conn.Endpoint) error {
	e, ok := ep.(*conn.StdNetEndpoint)
	if !ok {
		return conn.ErrWrongEndpointType
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.udp == nil {
		return net.ErrClosed
	}
	if s.blackhole {
		return nil
	}
	if s.timeout > 0 {
		if err := s.udp.SetWriteDeadline(time.Now().Add(s.timeout)); err != nil {
			return err
		}
	}
	if s.batch != nil && len(bufs) > 1 {
		return s.tx.send(s.batch, bufs, net.UDPAddrFromAddrPort(e.AddrPort))
	}
	for _, p := range bufs {
		if _, err := s.udp.WriteToUDPAddrPort(p, e.AddrPort); err != nil {
			return err
		}
	}
	return nil
}

func (s *configuredListener) BatchSize() int { return conn.NewStdNetBind().BatchSize() }
func (p *ProfileBind) configureListener(o Options) error {
	a, err := net.ResolveUDPAddr("udp", o.ListenAddr)
	if err != nil {
		return fmt.Errorf("server.listenAddr: %w", err)
	}
	ms := o.WriteTimeout
	if ms == 0 {
		ms = 10
	}
	sock := &configuredListener{addr: a, timeout: time.Duration(ms) * time.Millisecond}
	l := p.listener.links[0]
	l.socket = sock
	l.tx = sock
	return nil
}

func (s *configuredListener) ParseEndpoint(text string) (conn.Endpoint, error) {
	addr, err := netip.ParseAddrPort(text)
	if err != nil {
		return nil, err
	}
	return &conn.StdNetEndpoint{AddrPort: addr}, nil
}
