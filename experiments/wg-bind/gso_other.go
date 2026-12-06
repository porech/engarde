//go:build !linux

package wgbind

import "net"

type segmentWriter struct{}

func (*segmentWriter) write(batchSocket, [][]byte, net.Addr) (int, error) { return 0, nil }
