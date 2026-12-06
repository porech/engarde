//go:build !windows

package main

import (
	"golang.zx2c4.com/wireguard/ipc"
	"net"
)

func listen(name string) (net.Listener, error) {
	f, err := ipc.UAPIOpen(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return ipc.UAPIListen(name, f)
}
