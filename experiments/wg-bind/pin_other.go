//go:build !linux && !windows && !darwin

package wgbind

import (
	"errors"
	"syscall"
)

func pinSocket(syscall.RawConn, pathSpec, uint32) error {
	return errors.New("interface pinning unavailable")
}

func markSocket(syscall.RawConn, uint32) error { return nil }
