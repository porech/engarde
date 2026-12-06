package main

import (
	"fmt"
	"net"
	"strings"

	wgbind "github.com/porech/engarde/v2/experiments/wg-bind"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun"
	"golang.zx2c4.com/wireguard/windows/conf"
	"golang.zx2c4.com/wireguard/windows/tunnel/firewall"
	"golang.zx2c4.com/wireguard/windows/tunnel/winipcfg"
)

func windowsDeviceConfig(c *conf.Config) string {
	var out strings.Builder
	fmt.Fprintf(&out, "private_key=%x\nlisten_port=%d\nreplace_peers=true\n", c.Interface.PrivateKey[:], c.Interface.ListenPort)
	for _, p := range c.Peers {
		fmt.Fprintf(&out, "public_key=%x\npreshared_key=%x\npersistent_keepalive_interval=%d\n", p.PublicKey[:], p.PresharedKey[:], p.PersistentKeepalive)
		if !p.Endpoint.IsEmpty() {
			fmt.Fprintf(&out, "endpoint=%s\n", p.Endpoint.String())
		}
		for _, ip := range p.AllowedIPs {
			fmt.Fprintf(&out, "allowed_ip=%s\n", ip)
		}
	}
	return out.String()
}

func runWindowsProfile(name string, input windowsProfile, ready func() error, requests <-chan svc.ChangeRequest, status chan<- svc.Status) (result error) {
	c, err := conf.FromWgQuick(input.Profile, name)
	if err != nil {
		return fmt.Errorf("invalid WireGuard profile")
	}
	c.DeduplicateNetworkEntries()
	if err = c.ResolveEndpoints(); err != nil {
		return err
	}
	var endpoints []string
	var full4, full6 bool
	for _, p := range c.Peers {
		if !p.Endpoint.IsEmpty() {
			endpoints = append(endpoints, p.Endpoint.String())
		}
		for _, ip := range p.AllowedIPs {
			if ip.Bits() == 0 && !c.Interface.TableOff {
				if ip.Addr().Is4() {
					full4 = true
				} else {
					full6 = true
				}
			}
		}
	}
	groups, err := pathGroups(endpoints, input.Extra)
	if err != nil {
		return err
	}
	opts := input.Settings.role(groups)
	b, err := wgbind.NewManaged(groups, opts)
	if err != nil {
		return err
	}
	if _, err := net.InterfaceByName(name); err == nil {
		return fmt.Errorf("interface %s already exists", name)
	}
	t, err := tun.CreateTUNWithRequestedGUID(name, deterministicGUID(c), int(c.Interface.MTU))
	if err != nil {
		return err
	}
	b.SetTunnelName(name)
	native := t.(*tun.NativeTun)
	luid := winipcfg.LUID(native.LUID())
	up := false
	defer func() {
		if up {
			if err := runScriptCommand(c.Interface.PostDown, name); result == nil {
				result = err
			}
		}
	}()
	d := device.NewDevice(t, b, device.NewLogger(device.LogLevelError, "wg-engarde: "))
	defer d.Close()
	if err = runScriptCommand(c.Interface.PreUp, name); err != nil {
		return err
	}
	if err = enableFirewall(c, luid); err != nil {
		return err
	}
	defer firewall.DisableFirewall()
	if err = d.IpcSet(windowsDeviceConfig(c)); err != nil {
		return err
	}
	if err = d.Up(); err != nil {
		return err
	}
	if err = b.RefreshWindowsRoutes(luid, full4, full6); err != nil {
		return err
	}
	var families []winipcfg.AddressFamily
	defer func() {
		for _, f := range families {
			luid.FlushDNS(f)
			luid.FlushRoutes(f)
			luid.FlushIPAddresses(f)
		}
	}()
	for _, family := range []winipcfg.AddressFamily{windows.AF_INET, windows.AF_INET6} {
		families = append(families, family)
		if err = configureInterface(family, c, luid); err != nil {
			return err
		}
	}
	changes := make(chan struct{}, 1)
	notify := func() {
		select {
		case changes <- struct{}{}:
		default:
		}
	}
	rc, err := winipcfg.RegisterRouteChangeCallback(func(_ winipcfg.MibNotificationType, _ *winipcfg.MibIPforwardRow2) { notify() })
	if err != nil {
		return err
	}
	defer rc.Unregister()
	ic, err := winipcfg.RegisterInterfaceChangeCallback(func(_ winipcfg.MibNotificationType, i *winipcfg.MibIPInterfaceRow) {
		if i.InterfaceLUID != luid {
			notify()
		}
	})
	if err != nil {
		return err
	}
	defer ic.Unregister()
	refresh := func() error {
		if err := b.RefreshWindowsRoutes(luid, full4, full6); err != nil {
			return err
		}
		if c.Interface.MTU == 0 {
			return setAutoMTU(luid, native)
		}
		return nil
	}
	if err = refresh(); err != nil {
		return err
	}
	u, err := listen(name)
	if err != nil {
		return err
	}
	defer u.Close()
	errs := make(chan error, 1)
	go acceptUAPI(u, d.IpcHandle, errs)
	if err = runScriptCommand(c.Interface.PostUp, name); err != nil {
		return err
	}
	up = true
	defer func() {
		if err := runScriptCommand(c.Interface.PreDown, name); result == nil {
			result = err
		}
	}()
	stop, err := startManager(b, opts.WebManager)
	if err != nil {
		return err
	}
	defer stop()
	if err = ready(); err != nil {
		return err
	}
	for {
		select {
		case r := <-requests:
			switch r.Cmd {
			case svc.Stop, svc.Shutdown:
				status <- svc.Status{State: svc.StopPending, WaitHint: 20000}
				return nil
			case svc.Interrogate:
				status <- r.CurrentStatus
			}
		case <-changes:
			if err := refresh(); err != nil {
				return err
			}
		case err := <-errs:
			return err
		case <-d.Wait():
			return nil
		}
	}
}

// Use the active physical default route for each address family's MTU; clamp
// both to the smallest usable value because Wintun exposes a single TUN MTU.
func setAutoMTU(luid winipcfg.LUID, t *tun.NativeTun) error {
	var mtu uint32
	for _, f := range []winipcfg.AddressFamily{windows.AF_INET, windows.AF_INET6} {
		rows, err := winipcfg.GetIPForwardTable2(f)
		if err != nil {
			return err
		}
		var bestCost uint64 = ^uint64(0)
		var physical uint32
		for i := range rows {
			r := &rows[i]
			if r.InterfaceLUID == luid || r.DestinationPrefix.PrefixLength != 0 {
				continue
			}
			link, err := r.InterfaceLUID.Interface()
			if err != nil || link.OperStatus != winipcfg.IfOperStatusUp {
				continue
			}
			ipif, err := r.InterfaceLUID.IPInterface(f)
			if err != nil {
				continue
			}
			if cost := uint64(ipif.Metric) + uint64(r.Metric); cost < bestCost {
				physical, bestCost = link.MTU, cost
			}
		}
		if physical > 80 && (mtu == 0 || physical-80 < mtu) {
			mtu = physical - 80
		}
	}
	if mtu == 0 {
		return nil
	}
	if mtu < 1280 {
		mtu = 1280
	}
	for _, f := range []winipcfg.AddressFamily{windows.AF_INET, windows.AF_INET6} {
		row, err := luid.IPInterface(f)
		if err != nil {
			return err
		}
		if row.NLMTU != mtu {
			row.NLMTU = mtu
			if err = row.Set(); err != nil {
				return err
			}
		}
	}
	t.ForceMTU(int(mtu))
	return nil
}
