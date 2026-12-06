package main

import (
	"golang.zx2c4.com/wireguard/ipc"
	"net"
)

func listen(name string) (net.Listener, error) { return ipc.UAPIListen(name) }
