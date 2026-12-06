package wgbind

import (
	"syscall"

	"golang.org/x/sys/unix"
)

func pinSocket(raw syscall.RawConn, s pathSpec, _ uint32) error {
	level, opt := unix.IPPROTO_IP, unix.IP_BOUND_IF
	if s.src.Is6() {
		level, opt = unix.IPPROTO_IPV6, unix.IPV6_BOUND_IF
	}
	var e error
	if err := raw.Control(func(fd uintptr) { e = unix.SetsockoptInt(int(fd), level, opt, s.index) }); err != nil {
		return err
	}
	return e
}

func markSocket(syscall.RawConn, uint32) error { return nil }
