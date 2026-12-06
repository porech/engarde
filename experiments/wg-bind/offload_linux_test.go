package wgbind

import (
	"bytes"
	"encoding/binary"
	"net"
	"testing"
	"unsafe"

	"golang.org/x/net/ipv4"
	"golang.org/x/sys/unix"
	"golang.zx2c4.com/wireguard/conn"
)

type segmentCapture struct {
	packets  [][]byte
	calls    int
	fallback bool
}

func (c *segmentCapture) ReadBatch([]ipv4.Message, int) (int, error) { panic("write-only test") }
func (c *segmentCapture) WriteBatch(msgs []ipv4.Message, _ int) (int, error) {
	c.calls++
	for i, m := range msgs {
		if c.fallback && len(m.OOB) > 0 {
			return i, unix.EIO
		}
		payload := bytes.Join(m.Buffers, nil)
		size := len(payload)
		if len(m.OOB) > 0 {
			_, data, _, err := unix.ParseOneSocketControlMessage(m.OOB)
			if err != nil {
				return i, err
			}
			size = int(binary.NativeEndian.Uint16(data))
		}
		for len(payload) > 0 {
			n := min(len(payload), size)
			c.packets = append(c.packets, payload[:n])
			payload = payload[n:]
		}
	}
	return len(msgs), nil
}

func TestUDPBatchBoundariesAndFallback(t *testing.T) {
	for _, fallback := range []bool{false, true} {
		var input [][]byte
		for i := range 132 {
			size := 512
			if i == 0 || i == 65 {
				size = 128
			}
			input = append(input, bytes.Repeat([]byte{byte(i)}, size))
		}
		var w writeBatch
		c := &segmentCapture{fallback: fallback}
		if err := w.send(c, input, &net.UDPAddr{}); err != nil {
			t.Fatal(err)
		}
		if len(input) != len(c.packets) {
			t.Fatalf("expected %d datagrams, got %d", len(input), len(c.packets))
		}
		for i, p := range input {
			if !bytes.Equal(p, c.packets[i]) {
				t.Fatalf("changed datagram %d", i)
			}
		}
	}
}

func TestGROBoundaries(t *testing.T) {
	bufs := make([][]byte, 128)
	for i := range bufs {
		bufs[i] = make([]byte, 1024)
	}
	payload := bufs[127]
	for i := range 127 {
		payload[i] = byte(i)
	}
	oob := make([]byte, unix.CmsgSpace(4))
	h := (*unix.Cmsghdr)(unsafe.Pointer(&oob[0]))
	h.Level = unix.IPPROTO_UDP
	h.Type = unix.UDP_GRO
	h.SetLen(unix.CmsgLen(4))
	binary.NativeEndian.PutUint32(oob[unix.CmsgLen(0):], 1)
	msgs := []ipv4.Message{{Buffers: [][]byte{payload}, N: 127, OOB: oob, NN: len(oob)}}
	sizes := make([]int, 128)
	eps := make([]conn.Endpoint, 128)
	n := unpackDatagrams(msgs, bufs, sizes, eps, nil)
	if n != 127 {
		t.Fatal(n)
	}
	for i := range n {
		if sizes[i] != 1 || bufs[i][0] != byte(i) {
			t.Fatal(i)
		}
	}
}
