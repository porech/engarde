package wgbind

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"fmt"
	"net/netip"
	"strings"
	"testing"
	"time"

	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun/tuntest"
)

type testDevice struct {
	device *device.Device
	tunnel *tuntest.ChannelTUN
	public []byte
	ip     netip.Addr
}

func makeDevice(t *testing.T, address string, servers []string) testDevice {
	t.Helper()
	b, err := New(servers)
	if err != nil {
		t.Fatal(err)
	}
	tunnel := tuntest.NewChannelTUN()
	dev := device.NewDevice(tunnel.TUN(), b, device.NewLogger(device.LogLevelError, "test: "))
	t.Cleanup(dev.Close)
	k, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := dev.IpcSet(fmt.Sprintf("private_key=%x\n", k.Bytes())); err != nil {
		t.Fatal(err)
	}
	if err := dev.Up(); err != nil {
		t.Fatal(err)
	}
	return testDevice{dev, tunnel, k.PublicKey().Bytes(), netip.MustParseAddr(address)}
}

func transit(t *testing.T, src, dst testDevice) {
	t.Helper()
	packet := tuntest.Ping(dst.ip, src.ip)
	src.tunnel.Outbound <- packet
	select {
	case got := <-dst.tunnel.Inbound:
		if !bytes.Equal(got, packet) {
			t.Fatal("wrong decrypted packet")
		}
	case <-time.After(2 * device.RekeyTimeout):
		t.Fatal("timeout between", src.ip, "and", dst.ip)
	}
}

func TestTwoWireGuardClients(t *testing.T) {
	s := makeDevice(t, "10.9.0.1", nil)
	cfg, err := s.device.IpcGet()
	if err != nil {
		t.Fatal(err)
	}
	var remote string
	for _, line := range strings.Split(cfg, "\n") {
		if port, found := strings.CutPrefix(line, "listen_port="); found {
			remote = "127.0.0.1:" + port
			break
		}
	}
	if remote == "" {
		t.Fatal("missing server port")
	}
	var clients []testDevice
	for _, addr := range []string{"10.9.0.2", "10.9.0.3"} {
		c := makeDevice(t, addr, []string{remote})
		if err := s.device.IpcSet(fmt.Sprintf("public_key=%x\nallowed_ip=%s/32\n", c.public, c.ip)); err != nil {
			t.Fatal(err)
		}
		if err := c.device.IpcSet(fmt.Sprintf("public_key=%x\nallowed_ip=%s/32\nendpoint=%s\n", s.public, s.ip, remote)); err != nil {
			t.Fatal(err)
		}
		transit(t, c, s)
		clients = append(clients, c)
	}
	for _, c := range clients {
		transit(t, s, c)
	}
	// Closing and reopening the first device's real sockets leaves the second
	// device available; the first has to revalidate its transport.
	if err := clients[0].device.Down(); err != nil {
		t.Fatal(err)
	}
	transit(t, s, clients[1])
	if err := clients[0].device.Up(); err != nil {
		t.Fatal(err)
	}
	// With back-to-back handshakes the stock WireGuard responder may require
	// a retry. The timeout above allows its five-second retransmit interval.
	transit(t, clients[0], s)
	for _, c := range clients {
		transit(t, s, c)
	}
}
