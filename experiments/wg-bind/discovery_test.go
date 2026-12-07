package wgbind

import (
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestDiscoveredPathJoinsLiveDevice(t *testing.T) {
	hub := makeDevice(t, "10.9.9.1", nil)
	state, err := hub.device.IpcGet()
	if err != nil {
		t.Fatal(err)
	}
	var dst string
	for _, line := range strings.Split(state, "\n") {
		if port, ok := strings.CutPrefix(line, "listen_port="); ok {
			dst = "127.0.0.1:" + port
			break
		}
	}
	b, err := NewManaged([][]string{{dst}}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	nics, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	var loop net.Interface
	for _, n := range nics {
		if n.Flags&net.FlagLoopback != 0 {
			loop = n
			break
		}
	}
	if loop.Name == "" {
		t.Skip("no loopback for the isolated transport test")
	}
	var present atomic.Bool
	b.discovery.enumerate = func() ([]nic, error) {
		if !present.Load() {
			return nil, nil
		}
		return []nic{{name: loop.Name, index: loop.Index, addresses: []netip.Addr{netip.MustParseAddr("127.0.0.1")}}}, nil
	}
	client := deviceOnBind(t, "10.9.9.2", b)
	if err := hub.device.IpcSet(fmt.Sprintf("public_key=%x\nallowed_ip=%s/32\n", client.public, client.ip)); err != nil {
		t.Fatal(err)
	}
	if err := client.device.IpcSet(fmt.Sprintf("public_key=%x\nendpoint=%s\nallowed_ip=%s/32\n", hub.public, dst, hub.ip)); err != nil {
		t.Fatal(err)
	}
	active := func(want bool) {
		t.Helper()
		until := time.Now().Add(5 * time.Second)
		for time.Now().Before(until) {
			group := b.discovery.groups[0].bind
			group.mu.RLock()
			ok := len(group.links) > 0 && time.Now().Before(group.links[0].until)
			group.mu.RUnlock()
			if ok == want {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("path did not reach active=%t", want)
	}
	present.Store(true)
	b.discovery.changed()
	active(true)
	transit(t, client, hub)
	transit(t, hub, client)
	for _, op := range []string{"exclude", "reset-exclusions"} {
		if _, err := b.ChangeExclusion(op, loop.Name); err != nil {
			t.Fatal(err)
		}
		active(op == "reset-exclusions")
	}
	transit(t, client, hub)
	transit(t, hub, client)
	present.Store(false)
	b.discovery.changed()
	active(false)
}

func TestFutureInterfaceAndOfflineOverride(t *testing.T) {
	var opts Options
	opts.DstOverrides = append(opts.DstOverrides, DestinationOverride{"futureWAN", "pending.invalid:51820"})
	b, err := NewManaged([][]string{{"192.0.2.1:51820"}}, opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = b.ChangeExclusion("exclude", "futureWAN"); err != nil || !b.discovery.excluded("futureWAN") {
		t.Fatal("could not exclude a future interface")
	}
	if _, err = b.ChangeExclusion("reset-exclusions", ""); err != nil || b.discovery.excluded("futureWAN") {
		t.Fatal("could not reset future exclusions")
	}
}

func TestNativeAndRedundantPathsOnSameSession(t *testing.T) {
	serverBind, err := NewProfile(nil)
	if err != nil {
		t.Fatal(err)
	}
	server := deviceOnBind(t, "10.19.0.1", serverBind)
	remote := deviceEndpoint(t, server)
	clientBind, err := NewManaged([][]string{{remote}}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	interfaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	var loop *net.Interface
	for i := range interfaces {
		if interfaces[i].Flags&net.FlagLoopback != 0 {
			loop = &interfaces[i]
			break
		}
	}
	if loop == nil {
		t.Skip("no loopback for the isolated transport test")
	}
	var present atomic.Bool
	clientBind.discovery.enumerate = func() ([]nic, error) {
		if !present.Load() {
			return nil, nil
		}
		return []nic{{name: loop.Name, index: loop.Index, addresses: []netip.Addr{netip.MustParseAddr("127.0.0.1")}}}, nil
	}
	client := deviceOnBind(t, "10.19.0.2", clientBind)
	connectDevices(t, server, client, "")
	connectDevices(t, client, server, remote)
	direct := deviceEndpoint(t, client)
	checkTransit := func(native bool) {
		t.Helper()
		transit(t, client, server)
		transit(t, server, client)
		cfg, err := server.device.IpcGet()
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(cfg, "endpoint="+direct+"\n") != native {
			t.Fatalf("expected native=%t", native)
		}
	}
	checkTransit(true)
	for _, up := range []bool{true, false, true} {
		present.Store(up)
		clientBind.discovery.changed()
		group := clientBind.discovery.groups[0].bind
		until := time.Now().Add(5 * time.Second)
		for {
			group.mu.RLock()
			active := len(group.links) > 0 && time.Now().Before(group.links[0].until)
			group.mu.RUnlock()
			if active == up {
				break
			}
			if time.Now().After(until) {
				t.Fatalf("path did not reach active=%t", up)
			}
			time.Sleep(5 * time.Millisecond)
		}
		checkTransit(!up)
	}
}
