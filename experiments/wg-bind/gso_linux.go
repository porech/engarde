package wgbind

import (
	"encoding/binary"
	"errors"
	"net"
	"unsafe"

	"golang.org/x/net/ipv4"
	"golang.org/x/sys/unix"
)

// Linux UDP_SEGMENT accepts a scatter/gather superpacket and preserves the
// individual UDP datagrams on the wire. A shorter final segment ends a run.
type segmentWriter struct {
	disabled bool
	msgs     []ipv4.Message
}

func (w *segmentWriter) write(sock batchSocket, bufs [][]byte, addr net.Addr) (int, error) {
	if w.disabled || len(bufs) < 2 {
		return 0, nil
	}
	msgs := w.msgs[:0]
	for i := 0; i < len(bufs); {
		size := len(bufs[i])
		end := i + 1
		if size > 0 {
			for end < len(bufs) && end-i < 64 && size*(end-i)+len(bufs[end]) <= 65507 && len(bufs[end]) > 0 && len(bufs[end]) <= size {
				end++
				if len(bufs[end-1]) != size {
					break
				}
			}
		}
		idx := len(msgs)
		if idx < cap(msgs) {
			msgs = msgs[:idx+1]
		} else {
			msgs = append(msgs, ipv4.Message{})
		}
		m := &msgs[idx]
		m.Buffers = bufs[i:end]
		m.Addr = addr
		if end-i == 1 {
			m.OOB = m.OOB[:0]
		} else {
			space := unix.CmsgSpace(2)
			if cap(m.OOB) < space {
				m.OOB = make([]byte, space)
			} else {
				m.OOB = m.OOB[:space]
			}
			hdr := (*unix.Cmsghdr)(unsafe.Pointer(&m.OOB[0]))
			hdr.Level = unix.IPPROTO_UDP
			hdr.Type = unix.UDP_SEGMENT
			hdr.SetLen(unix.CmsgLen(2))
			binary.NativeEndian.PutUint16(m.OOB[unix.CmsgLen(0):], uint16(size))
		}
		i = end
	}
	w.msgs = msgs
	defer func() {
		for i := range msgs {
			msgs[i].Buffers = nil
			msgs[i].Addr = nil
		}
	}()
	consumed := 0
	for remaining := msgs; len(remaining) > 0; {
		n, err := sock.WriteBatch(remaining, 0)
		for _, m := range remaining[:max(0, n)] {
			consumed += len(m.Buffers)
		}
		if err != nil {
			if errors.Is(err, unix.EIO) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOPROTOOPT) || errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.EMSGSIZE) {
				w.disabled = true
				return consumed, nil
			}
			return consumed, err
		}
		remaining = remaining[n:]
	}
	return consumed, nil
}
