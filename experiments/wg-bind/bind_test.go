package wgbind

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/porech/engarde/v2/internal/protocol"
	"golang.zx2c4.com/wireguard/conn"
)

func TestPathReplacement(t *testing.T) {
	b, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	b.groups = make(map[protocol.Key]map[netip.AddrPort]*route)
	b.routes = make(map[netip.AddrPort]*route)
	key, other := protocol.Key{1}, protocol.Key{2}
	id := protocol.PathID{1}
	addr := func(port uint16) *conn.StdNetEndpoint {
		return &conn.StdNetEndpoint{AddrPort: netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), port)}
	}
	a, c, d := addr(10), addr(11), addr(12)
	t0 := time.Now()
	later := t0.Add(time.Second)
	if !b.register(a, key, id, true, t0) || !b.register(d, key, protocol.PathID{2}, true, t0) || !b.register(c, key, id, true, later) {
		t.Fatal("registration")
	}
	if b.routes[a.AddrPort] != nil || len(b.groups[key]) != 2 {
		t.Fatal("stale address or missing independent path")
	}
	if b.register(a, key, id, true, t0) {
		t.Fatal("older proof moved path back")
	}
	if !b.register(a, other, id, true, later) || len(b.groups[other]) != 1 || len(b.groups[key]) != 2 {
		t.Fatal("different identities sharing a path ID")
	}
	if !b.register(a, key, id, true, later.Add(time.Second)) || len(b.groups[other]) != 0 || len(b.groups[key]) != 2 || b.routes[c.AddrPort] != nil {
		t.Fatal("address handoff")
	}
	// Clients without the new optional TLV retain their independent leases.
	if !b.register(d, other, protocol.PathID{}, false, later.Add(time.Second)) || !b.register(c, other, protocol.PathID{}, false, later) || len(b.groups[other]) != 2 {
		t.Fatal("baseline paths")
	}
}

type datagram struct {
	ep conn.Endpoint
	p  []byte
}

func openTestBind(t *testing.T, b *Bind) (uint16, <-chan datagram) {
	t.Helper()
	r, port, err := b.Open(0)
	if err != nil {
		t.Fatal(err)
	}
	ch := make(chan datagram, 8)
	var wg sync.WaitGroup
	for _, receive := range r {
		wg.Add(1)
		go func() {
			defer wg.Done()
			bufs := make([][]byte, b.BatchSize())
			for i := range bufs {
				bufs[i] = make([]byte, 65535)
			}
			sizes := make([]int, len(bufs))
			eps := make([]conn.Endpoint, len(bufs))
			for {
				n, err := receive(bufs, sizes, eps)
				if err != nil {
					if !errors.Is(err, net.ErrClosed) {
						t.Errorf("receive: %v", err)
					}
					return
				}
				for i, size := range sizes[:n] {
					if size > 0 {
						ch <- datagram{eps[i], append([]byte(nil), bufs[i][:size]...)}
					}
				}
			}
		}()
	}
	t.Cleanup(func() {
		if err := b.Close(); err != nil {
			t.Error(err)
		}
		wg.Wait()
	})
	return port, ch
}
func expect(t *testing.T, ch <-chan datagram, p []byte) conn.Endpoint {
	t.Helper()
	select {
	case d := <-ch:
		if !bytes.Equal(d.p, p) {
			t.Fatal("unexpected data")
		}
		return d.ep
	case <-time.After(4 * time.Second):
		t.Fatal("timed out receiving data")
		return nil
	}
}
func TestSocketRoundTrip(t *testing.T) {
	server, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	port, serverRx := openTestBind(t, server)
	for index, host := range []string{"127.0.0.1", "::1"} {
		i := byte(index)
		remote := net.JoinHostPort(host, fmt.Sprint(port))
		client, err := New([]string{remote})
		if err != nil {
			t.Fatal(err)
		}
		_, clientRx := openTestBind(t, client)
		end, err := client.ParseEndpoint(remote)
		if err != nil {
			t.Fatal(err)
		}
		init := make([]byte, 148)
		init[0], init[4] = 1, i
		if err := client.Send([][]byte{init}, end); err != nil {
			t.Fatal(err)
		}
		learned := expect(t, serverRx, init)
		reply := make([]byte, 32)
		reply[0], reply[4] = 4, i
		if err := server.Send([][]byte{reply}, learned); err != nil {
			t.Fatal(err)
		}
		expect(t, clientRx, reply)
	}
}

func TestConcurrentHandshakeReplicas(t *testing.T) {
	h := new(handshakeHistory)
	now := time.Now()
	p := make([]byte, 148)
	p[0] = 1
	accepted := make(chan bool, 16)
	var done sync.WaitGroup
	for i := 0; i < 16; i++ {
		done.Add(1)
		go func() { defer done.Done(); accepted <- h.first(p, now) }()
	}
	done.Wait()
	close(accepted)
	first := 0
	for ok := range accepted {
		if ok {
			first++
		}
	}
	if first != 1 {
		t.Fatalf("passed %d identical copies", first)
	}
	p[24]++
	if !h.first(p, now) {
		t.Fatal("different handshake discarded")
	}
	if !h.first(p, now.Add(3*time.Second)) {
		t.Fatal("history did not expire")
	}
}
