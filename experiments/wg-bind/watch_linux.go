//go:build linux

package wgbind

import (
	"os"

	"golang.org/x/sys/unix"
)

// The periodic scan also covers missing/coalesced OS notifications.
func watchChanges(notify func()) func() {
	fd, err := interfaceEvents()
	if err != nil {
		return func() {}
	}
	unix.CloseOnExec(fd)
	if err = unix.SetNonblock(fd, true); err != nil {
		unix.Close(fd)
		return func() {}
	}
	f := os.NewFile(uintptr(fd), "interface-events")
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 8192)
		for {
			if _, err := f.Read(buf); err != nil {
				return
			}
			notify()
		}
	}()
	return func() { f.Close(); <-done }
}
