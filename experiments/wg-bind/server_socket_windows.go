package wgbind

import (
	"math/bits"
	"net"

	"golang.org/x/sys/windows"
)

func (s *configuredListener) bindInterface(index uint32, v4, blackhole bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.udp == nil {
		return net.ErrClosed
	}
	level := windows.IPPROTO_IPV6
	if v4 {
		level = windows.IPPROTO_IP
		index = bits.ReverseBytes32(index)
	}
	raw, err := s.udp.SyscallConn()
	if err != nil {
		return err
	}
	var sockErr error
	if err = raw.Control(func(fd uintptr) { sockErr = windows.SetsockoptInt(windows.Handle(fd), level, 31, int(index)) }); err != nil {
		return err
	}
	if sockErr == nil {
		s.blackhole = blackhole
	}
	return sockErr
}

func (s *configuredListener) BindSocketToInterface4(i uint32, b bool) error {
	return s.bindInterface(i, true, b)
}

func (s *configuredListener) BindSocketToInterface6(i uint32, b bool) error {
	return s.bindInterface(i, false, b)
}
