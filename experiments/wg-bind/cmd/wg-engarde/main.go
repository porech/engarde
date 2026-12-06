// wg-engarde runs a wireguard-go device in the foreground with the Engarde Bind.
package main

import (
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"

	wgbind "github.com/porech/engarde/v2/experiments/wg-bind"
	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun"
)

func run() error {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "-v", "--version":
			fmt.Println("wg-engarde (protocol v2)")
			return nil
		case "list-interfaces":
			return wgbind.ListInterfaces(os.Stdout)
		case "relay":
			return relay(os.Args[2:])
		case "up", "down", "status":
			return manage(os.Args[1], os.Args[2:])
		case "--help", "-h", "help":
			usage()
			return nil
		}
		if handled, err := internalCommand(os.Args[1:]); handled {
			return err
		}
	}
	paths := flag.String("paths", "", "comma-separated server IP:port[@localPort], one per uplink (empty on server)")
	flag.Parse()
	if flag.NArg() != 1 {
		return fmt.Errorf("usage: wg-engarde [-paths addr:port,...] interface")
	}
	var servers []string
	if *paths != "" {
		servers = strings.Split(*paths, ",")
	}
	b, err := wgbind.New(servers)
	if err != nil {
		return err
	}
	return serve(flag.Arg(0), b, nil)
}

func serve(ifname string, b conn.Bind, ready func(string) error) error {
	t, err := tun.CreateTUN(ifname, 1420)
	if err != nil {
		return err
	}
	name, err := t.Name()
	if err != nil {
		t.Close()
		return err
	}
	if p, ok := b.(*wgbind.ProfileBind); ok {
		p.SetTunnelName(name)
	}
	d := device.NewDevice(t, b, device.NewLogger(device.LogLevelError, "wg-engarde: "))
	defer d.Close()
	u, err := listen(name)
	if err != nil {
		return err
	}
	defer u.Close()
	if ready != nil {
		if err := ready(name); err != nil {
			return err
		}
	}
	return waitDevice(d, u)
}

func waitDevice(d *device.Device, u net.Listener) error {
	errs := make(chan error, 1)
	go func() {
		for {
			c, err := u.Accept()
			if err != nil {
				errs <- err
				return
			}
			go d.IpcHandle(c)
		}
	}()
	term := make(chan os.Signal, 1)
	signal.Notify(term, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(term)
	select {
	case <-term:
	case err := <-errs:
		return err
	case <-d.Wait():
	}
	return nil
}
func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
