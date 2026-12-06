package main

import (
	"bufio"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"strings"
	"time"
)

// Show only public fields. The WireGuard UAPI also returns private and preshared keys.
func showStatus(c net.Conn, name string, out io.Writer) error {
	defer c.Close()
	if err := c.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	if _, err := io.WriteString(c, "get=1\n\n"); err != nil {
		return err
	}
	scanner := bufio.NewScanner(c)
	var report strings.Builder
	fmt.Fprintf(&report, "interface: %s\n", name)
	if link, err := net.InterfaceByName(name); err == nil {
		fmt.Fprintf(&report, "  MTU: %d\n", link.MTU)
		if addresses, err := link.Addrs(); err == nil {
			for _, addr := range addresses {
				fmt.Fprintf(&report, "  address: %s\n", addr)
			}
		}
	}
	for scanner.Scan() {
		k, v, ok := strings.Cut(scanner.Text(), "=")
		if !ok {
			continue
		}
		switch k {
		case "public_key":
			key, err := hex.DecodeString(v)
			if err != nil {
				return fmt.Errorf("invalid public key in device status")
			}
			fmt.Fprintf(&report, "peer: %s\n", base64.StdEncoding.EncodeToString(key))
		case "listen_port", "fwmark", "endpoint", "allowed_ip", "rx_bytes", "tx_bytes", "last_handshake_time_sec":
			fmt.Fprintf(&report, "  %s: %s\n", k, v)
		case "errno":
			if v != "0" {
				return fmt.Errorf("device status failed (errno %s)", v)
			}
			_, err := io.WriteString(out, report.String())
			return err
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return io.ErrUnexpectedEOF
}
