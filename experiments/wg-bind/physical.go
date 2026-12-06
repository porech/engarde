package wgbind

import (
	"context"
	"net"
	"net/netip"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
	"golang.zx2c4.com/wireguard/conn"
)

type batchSocket interface {
	ReadBatch([]ipv4.Message, int) (int, error)
	WriteBatch([]ipv4.Message, int) (int, error)
}

type physical struct {
	*net.UDPConn
	spec    pathSpec
	timeout time.Duration
	batch   batchSocket
	txMu    sync.Mutex
	tx      writeBatch
	failed  atomic.Bool
	gro     bool
}

func openPhysical(ctx context.Context, s pathSpec, mark uint32, ms int) (*physical, error) {
	if ms == 0 {
		ms = 10
	}
	network := "udp6"
	if s.src.Is4() {
		network = "udp4"
	}
	dial := net.Dialer{LocalAddr: net.UDPAddrFromAddrPort(netip.AddrPortFrom(s.src, 0)), Control: func(_, _ string, raw syscall.RawConn) error { return pinSocket(raw, s, mark) }}
	c, err := dial.DialContext(ctx, network, s.dst.String())
	if err != nil {
		return nil, err
	}
	p := &physical{UDPConn: c.(*net.UDPConn), spec: s, timeout: time.Duration(ms) * time.Millisecond}
	p.batch = packetBatch(p.UDPConn, s.src.Is4())
	return p, nil
}

func packetBatch(c *net.UDPConn, v4 bool) batchSocket {
	if runtime.GOOS != "linux" {
		return nil
	}
	if v4 {
		return ipv4.NewPacketConn(c)
	}
	return ipv6.NewPacketConn(c)
}

func (p *physical) setMark(mark uint32) error {
	raw, err := p.SyscallConn()
	if err != nil {
		return err
	}
	return markSocket(raw, mark)
}

func (p *physical) Send(bufs [][]byte, _ conn.Endpoint) error {
	p.txMu.Lock()
	defer p.txMu.Unlock()
	if p.timeout > 0 {
		if err := p.SetWriteDeadline(time.Now().Add(p.timeout)); err != nil {
			return err
		}
	}
	if p.batch == nil || len(bufs) == 1 {
		for _, b := range bufs {
			if _, err := p.Write(b); err != nil {
				return err
			}
		}
		return nil
	}
	return p.tx.send(p.batch, bufs, nil)
}

type writeBatch struct {
	gso  segmentWriter
	msgs []ipv4.Message
}

func (w *writeBatch) send(sock batchSocket, bufs [][]byte, addr net.Addr) error {
	n, err := w.gso.write(sock, bufs, addr)
	if err != nil || n == len(bufs) {
		return err
	}
	bufs = bufs[n:]
	for len(w.msgs) < len(bufs) {
		w.msgs = append(w.msgs, ipv4.Message{Buffers: make([][]byte, 1)})
	}
	msgs := w.msgs[:len(bufs)]
	for i, b := range bufs {
		msgs[i].Buffers[0] = b
		msgs[i].Addr = addr
	}
	defer func() {
		for i := range msgs {
			msgs[i].Buffers[0] = nil
			msgs[i].Addr = nil
		}
	}()
	for pending := msgs; len(pending) > 0; {
		n, err := sock.WriteBatch(pending, 0)
		if err != nil {
			return err
		}
		pending = pending[n:]
	}
	return nil
}

type pathReaders interface {
	add(*Bind, *link) error
	remove(*link)
	receive([][]byte, []int, []conn.Endpoint) (int, error)
	close()
}
