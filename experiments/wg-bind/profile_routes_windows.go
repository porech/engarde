package wgbind

import (
	"fmt"
	"net/netip"

	"golang.org/x/sys/windows"
	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/windows/tunnel/winipcfg"
)

type platformRoutes struct {
	tunnel       winipcfg.LUID
	full4, full6 bool
}

// RefreshWindowsRoutes also remembers the policy for UAPI listen-port changes.
func (p *ProfileBind) RefreshWindowsRoutes(tunnel winipcfg.LUID, full4, full6 bool) error {
	p.lifecycle.Lock()
	defer p.lifecycle.Unlock()
	p.platformRoutes = platformRoutes{tunnel, full4, full6}
	if !p.opened {
		return nil
	}
	return p.applyRoutes()
}

func (p *ProfileBind) applyRoutes() error {
	if p.tunnel == 0 {
		return nil
	}
	for _, family := range []winipcfg.AddressFamily{windows.AF_INET, windows.AF_INET6} {
		routes, err := winipcfg.GetIPForwardTable2(family)
		if err != nil {
			return err
		}
		apply := func(l *link) error {
			v4 := family == windows.AF_INET
			if l.addr.IsValid() && l.addr.Addr().Is4() != v4 {
				return nil
			}
			if !l.addr.IsValid() && !(v4 && p.full4 || !v4 && p.full6) {
				return nil
			}
			if (v4 && !l.has4) || (!v4 && !l.has6) {
				return nil
			}
			index := bestInterface(routes, p.tunnel, l.addr.Addr(), family)
			b := l.socket.(conn.BindSocketToInterface)
			if v4 {
				return b.BindSocketToInterface4(index, index == 0)
			}
			return b.BindSocketToInterface6(index, index == 0)
		}
		if err := apply(p.listener.links[0]); err != nil {
			return err
		}
		for _, b := range p.outgoing {
			for _, l := range b.links {
				if err := apply(l); err != nil {
					return fmt.Errorf("select route to %s: %w", l.addr, err)
				}
			}
		}
	}
	return nil
}

func bestInterface(routes []winipcfg.MibIPforwardRow2, tunnel winipcfg.LUID, dst netip.Addr, family winipcfg.AddressFamily) uint32 {
	bestBits := -1
	var metric uint64
	var index uint32
	for i := range routes {
		r := &routes[i]
		prefix := r.DestinationPrefix.Prefix()
		if r.InterfaceLUID == tunnel || prefix.Bits() < bestBits {
			continue
		}
		if dst.IsValid() {
			if !prefix.Contains(dst) {
				continue
			}
		} else if prefix.Bits() != 0 {
			continue
		}
		link, err := r.InterfaceLUID.Interface()
		if err != nil || link.OperStatus != winipcfg.IfOperStatusUp {
			continue
		}
		ipif, err := r.InterfaceLUID.IPInterface(family)
		if err != nil {
			continue
		}
		cost := uint64(r.Metric) + uint64(ipif.Metric)
		if prefix.Bits() > bestBits || cost < metric {
			bestBits, metric, index = prefix.Bits(), cost, r.InterfaceIndex
		}
	}
	return index
}
