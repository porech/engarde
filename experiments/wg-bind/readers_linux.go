package wgbind

import (
	"encoding/binary"
	"errors"
	"net"
	"sync"
	"sync/atomic"

	"golang.org/x/net/ipv4"
	"golang.org/x/sys/unix"
	"golang.zx2c4.com/wireguard/conn"
)

// WireGuard supplies the receive buffers. A single level-triggered epoll set
// lets interfaces join or leave without restarting its receive worker. Tokens
// identify socket generations even if Linux recycles a file descriptor.
type linuxReaders struct {
	poll, wake int
	mu         sync.RWMutex
	next       int32
	entries    map[int32]conn.ReceiveFunc
	tokens     map[*link]int32
	reading    sync.Mutex
	closed     atomic.Bool
}

func newPathReaders() (pathReaders, error) {
	p, err := unix.EpollCreate1(unix.EPOLL_CLOEXEC)
	if err != nil {
		return nil, err
	}
	wake, err := unix.Eventfd(0, unix.EFD_NONBLOCK|unix.EFD_CLOEXEC)
	if err != nil {
		unix.Close(p)
		return nil, err
	}
	if err = unix.EpollCtl(p, unix.EPOLL_CTL_ADD, wake, &unix.EpollEvent{Events: unix.EPOLLIN}); err != nil {
		unix.Close(p)
		unix.Close(wake)
		return nil, err
	}
	return &linuxReaders{poll: p, wake: wake, entries: map[int32]conn.ReceiveFunc{}, tokens: map[*link]int32{}}, nil
}

func (r *linuxReaders) add(b *Bind, l *link) error {
	raw, err := l.path.SyscallConn()
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for {
		r.next++
		if r.next != 0 && r.entries[r.next] == nil {
			break
		}
	}
	token := r.next
	var sockErr error
	if err = raw.Control(func(fd uintptr) {
		// UDP_GRO lets one syscall receive coalesced wire datagrams. Older
		// kernels use ordinary recvmmsg on the same socket.
		l.path.gro = unix.SetsockoptInt(int(fd), unix.IPPROTO_UDP, unix.UDP_GRO, 1) == nil
		sockErr = unix.EpollCtl(r.poll, unix.EPOLL_CTL_ADD, int(fd), &unix.EpollEvent{Events: unix.EPOLLIN, Fd: token})
	}); err != nil {
		return err
	}
	if sockErr != nil {
		return sockErr
	}
	var msgs []ipv4.Message
	read := b.receiver(l, func(bufs [][]byte, sizes []int, eps []conn.Endpoint) (int, error) {
		batch := min(16, len(bufs))
		if l.path.gro {
			batch = 1
		}
		if len(msgs) != batch {
			msgs = make([]ipv4.Message, batch)
			if l.path.gro {
				for i := range msgs {
					msgs[i].OOB = make([]byte, unix.CmsgSpace(4))
				}
			}
		}
		offset := 0
		if l.path.gro {
			offset = len(bufs) - batch
		}
		for i := range msgs {
			msgs[i].Buffers = bufs[offset+i : offset+i+1]
		}
		n, err := l.path.batch.ReadBatch(msgs, 0)
		if err != nil {
			return 0, err
		}
		if l.path.gro {
			return unpackDatagrams(msgs[:n], bufs, sizes, eps, l.remote), nil
		}
		for i := 0; i < n; i++ {
			sizes[i] = msgs[i].N
			eps[i] = l.remote
		}
		return n, err
	})
	r.entries[token] = func(bufs [][]byte, sizes []int, eps []conn.Endpoint) (int, error) {
		n, err := read(bufs, sizes, eps)
		if err != nil {
			l.path.failed.Store(true)
			r.remove(l)
			return 0, nil
		}
		return n, nil
	}
	r.tokens[l] = token
	return nil
}

func (r *linuxReaders) remove(l *link) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if token, ok := r.tokens[l]; ok {
		if raw, err := l.path.SyscallConn(); err == nil {
			raw.Control(func(fd uintptr) { unix.EpollCtl(r.poll, unix.EPOLL_CTL_DEL, int(fd), nil) })
		}
		delete(r.tokens, l)
		delete(r.entries, token)
	}
}

func (r *linuxReaders) receive(bufs [][]byte, sizes []int, eps []conn.Endpoint) (int, error) {
	r.reading.Lock()
	defer r.reading.Unlock()
	var events [1]unix.EpollEvent
	for !r.closed.Load() {
		_, err := unix.EpollWait(r.poll, events[:], -1)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return 0, err
		}
		r.mu.RLock()
		read := r.entries[events[0].Fd]
		r.mu.RUnlock()
		if read != nil {
			return read(bufs, sizes, eps)
		}
	}
	return 0, net.ErrClosed
}

func (r *linuxReaders) close() {
	r.closed.Store(true)
	// Any nonzero native uint64 wakes eventfd on both endian architectures.
	unix.Write(r.wake, []byte{1, 1, 1, 1, 1, 1, 1, 1})
	r.reading.Lock()
	defer r.reading.Unlock()
	unix.Close(r.poll)
	unix.Close(r.wake)
}

// Read the GRO message into the last slot so expansion into the leading
// WireGuard buffers cannot overwrite another unread datagram.
func unpackDatagrams(messages []ipv4.Message, bufs [][]byte, sizes []int, eps []conn.Endpoint, ep conn.Endpoint) int {
	count := 0
	for i := range messages {
		m := &messages[i]
		if m.N == 0 || m.Flags&(unix.MSG_TRUNC|unix.MSG_CTRUNC) != 0 {
			continue
		}
		size := m.N
		for oob := m.OOB[:m.NN]; len(oob) > 0; {
			hdr, data, tail, err := unix.ParseOneSocketControlMessage(oob)
			if err != nil {
				return count
			}
			if hdr.Level == unix.IPPROTO_UDP && hdr.Type == unix.UDP_GRO && len(data) >= 4 {
				size = int(binary.NativeEndian.Uint32(data))
				break
			}
			oob = tail
		}
		if size <= 0 || (m.N+size-1)/size > len(bufs)-count {
			continue
		}
		payload := m.Buffers[0][:m.N]
		for len(payload) > 0 {
			n := min(len(payload), size)
			copy(bufs[count], payload[:n])
			sizes[count] = n
			eps[count] = ep
			count++
			payload = payload[n:]
		}
	}
	return count
}
