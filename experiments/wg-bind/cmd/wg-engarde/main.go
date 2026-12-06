// wg-engarde runs a wireguard-go device in the foreground with the Engarde Bind.
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"

	wgbind "github.com/porech/engarde/v2/experiments/wg-bind"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun"
)

func run() error {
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
	t, err := tun.CreateTUN(flag.Arg(0), 1420)
	if err != nil {
		return err
	}
	name, err := t.Name()
	if err != nil {
		t.Close()
		return err
	}
	d := device.NewDevice(t, b, device.NewLogger(device.LogLevelError, "wg-engarde: "))
	defer d.Close()
	u, err := listen(name)
	if err != nil {
		return err
	}
	defer u.Close()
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
