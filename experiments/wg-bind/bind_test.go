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

func TestNativePacketOnRegisteredTuple(t *testing.T) {
	profile, err := NewProfile(nil)
	if err != nil {
		t.Fatal(err)
	}
	b := profile.listener
	b.groups = make(map[protocol.Key]map[netip.AddrPort]*route)
	b.routes = make(map[netip.AddrPort]*route)
	src := &conn.StdNetEndpoint{AddrPort: netip.MustParseAddrPort("127.0.0.1:51820")}
	if !b.register(src, protocol.Key{1}, protocol.PathID{1}, true, time.Now().Add(time.Minute)) {
		t.Fatal("registration")
	}
	packets := [][]byte{make([]byte, 32), make([]byte, 32)}
	packets[0][0], packets[1][0], packets[1][3] = 4, 4, protocol.UplinkMarker
	sizes := []int{32, 32}
	ends := []conn.Endpoint{src, src}
	read := b.receiver(b.links[0], func([][]byte, []int, []conn.Endpoint) (int, error) { return 2, nil })
	if _, err := read(packets, sizes, ends); err != nil {
		t.Fatal(err)
	}
	if sizes[0] != 32 || sizes[1] != 32 || ends[0] != src || ends[1] != b.routes[src.AddrPort].end || !bytes.Equal(packets[0], packets[1]) {
		t.Fatal("native and marked datagrams did not retain distinct return endpoints")
	}
}

func TestSharedProfileEndpointUsesNativeRoute(t *testing.T) {
	const remote = "127.0.0.1:51820"
	p, err := NewManaged([][]string{{remote}, {remote}}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	ep, err := p.ParseEndpoint(remote)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := ep.(*conn.StdNetEndpoint); !ok || len(p.discovery.groups) != 0 {
		t.Fatal("shared destination attributed to a redundant path group")
	}
	if got := p.OuterAddresses(); len(got) != 1 || got[0] != remote {
		t.Fatal(got)
	}
}

func TestBaselineClientOnMixedListener(t *testing.T) {
	profile, err := NewProfile(nil)
	if err != nil {
		t.Fatal(err)
	}
	port, received := openTestBind(t, profile.listener)
	addr := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(port)}
	client, err := net.DialUDP("udp4", nil, addr)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := client.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	exchange := func(request []byte) []byte {
		t.Helper()
		if _, err := client.Write(request); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 1200)
		n, err := client.Read(buf)
		if err != nil {
			t.Fatal(err)
		}
		return buf[:n]
	}
	id, err := New([]string{addr.String()})
	if err != nil {
		t.Fatal(err)
	}
	hello, err := protocol.NewHello(id.key)
	if err != nil {
		t.Fatal(err)
	}
	proof, _, caps := protocol.NewProof(id.private, hello, exchange(hello))
	if caps != protocol.FastRevalidation || !protocol.AcceptReady(exchange(proof), proof) {
		t.Fatal("baseline registration")
	}
	body := make([]byte, 32)
	body[0] = 4
	if _, err := client.Write(body); err != nil {
		t.Fatal(err)
	}
	ep := expect(t, received, body)
	if _, ok := ep.(*conn.StdNetEndpoint); !ok {
		t.Fatal("unmarked packet assigned to redundant group")
	}
	if err := profile.Send([][]byte{body}, ep); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 32)
	if n, err := client.Read(buf); err != nil || n != len(body) || !bytes.Equal(body, buf) {
		t.Fatal("native response", err)
	}
}

type writeResult struct{ err error }

func (w writeResult) Send([][]byte, conn.Endpoint) error { return w.err }

func TestReplicationCountsSuccessfulBatchWrites(t *testing.T) {
	group := []string{"127.0.0.1:9010", "127.0.0.1:9011", "127.0.0.1:9012"}
	profile, err := NewManaged([][]string{group}, Options{WebManager: WebOptions{ListenAddr: "127.0.0.1:9001"}})
	if err != nil {
		t.Fatal(err)
	}
	b := profile.outgoing[0]
	now := time.Now()
	b.lastReady = now
	for _, l := range b.links {
		l.until = now.Add(time.Minute)
		l.tx = writeResult{}
	}
	b.links[1].tx = writeResult{net.ErrClosed}
	bufs := [][]byte{make([]byte, 32), make([]byte, 32)}
	bufs[0][0], bufs[1][0] = 4, 4
	b.sendLocked(bufs, b.links[0].end, now)
	g := profile.replicationStatus(now)[0]
	if g.Validated != 3 || g.Sent != 2 || g.ExtraCopies != 2 || g.Paths[0].TX != 2 || g.Paths[1].TX != 0 || g.Paths[2].TX != 2 {
		t.Fatalf("failed writes counted in replication: %+v", g)
	}
	for _, l := range b.links {
		l.until = now
	}
	b.sendLocked(bufs, b.links[0].end, now)
	g = profile.replicationStatus(now)[0]
	if g.Validated != 0 || g.Sent != 2 || g.ExtraCopies != 2 {
		t.Fatalf("expired paths counted: %+v", g)
	}
}
