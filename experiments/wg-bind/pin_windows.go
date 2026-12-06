package wgbind

import (
	"math/bits"
	"syscall"

	"golang.org/x/sys/windows"
)

func pinSocket(raw syscall.RawConn, s pathSpec, _ uint32) error {
	level, index := windows.IPPROTO_IP, int(bits.ReverseBytes32(uint32(s.index)))
	if s.src.Is6() {
		level, index = windows.IPPROTO_IPV6, s.index
	}
	var e error
	if err := raw.Control(func(fd uintptr) { e = windows.SetsockoptInt(windows.Handle(fd), level, 31, index) }); err != nil {
		return err
	}
	return e
}

func markSocket(syscall.RawConn, uint32) error { return nil }
