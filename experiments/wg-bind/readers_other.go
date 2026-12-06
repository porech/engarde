//go:build !linux

package wgbind

import (
	"net"
	"sync"

	"golang.zx2c4.com/wireguard/conn"
)

type delivery struct {
	buffers [][]byte
	sizes   []int
	ends    []conn.Endpoint
	done    chan struct{}
}

type portableReaders struct {
	stop    chan struct{}
	packets chan delivery
	workers sync.WaitGroup
}

func newPathReaders() (pathReaders, error) {
	return &portableReaders{stop: make(chan struct{}), packets: make(chan delivery)}, nil
}

func (r *portableReaders) add(b *Bind, l *link) error {
	r.workers.Add(1)
	go func() {
		defer r.workers.Done()
		defer l.path.failed.Store(true)
		bufs := [][]byte{make([]byte, 65535)}
		sizes := make([]int, 1)
		eps := make([]conn.Endpoint, 1)
		recv := b.receiver(l, func(bufs [][]byte, sizes []int, eps []conn.Endpoint) (int, error) {
			n, err := l.path.Read(bufs[0])
			sizes[0] = n
			eps[0] = l.remote
			return 1, err
		})
		ack := make(chan struct{})
		for {
			_, err := recv(bufs, sizes, eps)
			if err != nil {
				return
			}
			if sizes[0] == 0 {
				continue
			}
			select {
			case r.packets <- delivery{bufs, sizes, eps, ack}:
				<-ack
			case <-r.stop:
				return
			}
		}
	}()
	return nil
}

func (*portableReaders) remove(*link) {}
func (r *portableReaders) close()     { close(r.stop); r.workers.Wait() }
func (r *portableReaders) receive(bufs [][]byte, sizes []int, eps []conn.Endpoint) (int, error) {
	select {
	case <-r.stop:
		return 0, net.ErrClosed
	case v := <-r.packets:
		n := copy(bufs[0], v.buffers[0][:v.sizes[0]])
		sizes[0] = n
		eps[0] = v.ends[0]
		v.done <- struct{}{}
		return 1, nil
	}
}
