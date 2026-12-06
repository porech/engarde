package wgbind

import (
	"syscall"

	"golang.org/x/sys/unix"
)

func pinSocket(raw syscall.RawConn, s pathSpec, mark uint32) error {
	var e error
	if err := raw.Control(func(fd uintptr) {
		e = unix.SetsockoptString(int(fd), unix.SOL_SOCKET, unix.SO_BINDTODEVICE, s.name)
		if e == nil && mark != 0 {
			e = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_MARK, int(mark))
		}
	}); err != nil {
		return err
	}
	return e
}

func markSocket(raw syscall.RawConn, mark uint32) error {
	var e error
	if err := raw.Control(func(fd uintptr) { e = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_MARK, int(mark)) }); err != nil {
		return err
	}
	return e
}

func interfaceEvents() (int, error) {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_ROUTE)
	if err != nil {
		return -1, err
	}
	err = unix.Bind(fd, &unix.SockaddrNetlink{Family: unix.AF_NETLINK, Groups: unix.RTMGRP_LINK | unix.RTMGRP_IPV4_IFADDR | unix.RTMGRP_IPV6_IFADDR})
	if err != nil {
		unix.Close(fd)
		return -1, err
	}
	return fd, nil
}
