package wgbind

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/porech/engarde/v2/internal/protocol"
	"golang.zx2c4.com/wireguard/conn"
)

type WebOptions struct {
	ListenAddr string `yaml:"listenAddr"`
	Username   string `yaml:"username"`
	Password   string `yaml:"password"`
}

type DestinationOverride struct {
	IfName  string `yaml:"ifName"`
	DstAddr string `yaml:"dstAddr"`
}

type Options struct {
	Description        string                `yaml:"description"`
	DstAddr            string                `yaml:"dstAddr"`
	ListenAddr         string                `yaml:"listenAddr"`
	WriteTimeout       int                   `yaml:"writeTimeout"`
	ClientTimeout      uint32                `yaml:"clientTimeout"`
	ExcludedInterfaces []string              `yaml:"excludedInterfaces"`
	InterfaceLabels    map[string]string     `yaml:"interfaceLabels"`
	DstOverrides       []DestinationOverride `yaml:"dstOverrides"`
	WebManager         WebOptions            `yaml:"webManager"`
}

type remoteGroup struct {
	bind        *Bind
	primary     string
	destination *target
	overrides   map[string]*target
}

type target struct {
	text, host string
	port       uint16
	addr       netip.AddrPort
}
type discovery struct {
	names        map[string]*target
	cancel       context.CancelFunc
	enumerate    func() ([]nic, error)
	stopWatching func()
	readers      pathReaders
	groups       []*remoteGroup
	opts         Options
	mu           sync.Mutex
	tunnel       string
	swaps        map[string]bool
	mark         uint32
	stop         chan struct{}
	wake         chan struct{}
	wg           sync.WaitGroup
}

type nic struct {
	name      string
	index     int
	addresses []netip.Addr
}

func interfaces() ([]nic, error) {
	list, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var result []nic
	for _, iface := range list {
		n := nic{name: iface.Name, index: iface.Index}
		if iface.Flags&net.FlagUp != 0 && iface.Flags&net.FlagLoopback == 0 {
			addrs, err := iface.Addrs()
			if err != nil {
				continue
			}
			for _, a := range addrs {
				prefix, err := netip.ParsePrefix(a.String())
				if err == nil && prefix.Addr().IsGlobalUnicast() {
					n.addresses = append(n.addresses, prefix.Addr().Unmap())
				}
			}
		}
		result = append(result, n)
	}
	return result, nil
}

func NewManaged(groups [][]string, opts Options) (*ProfileBind, error) {
	d := &discovery{names: map[string]*target{}, enumerate: interfaces, opts: opts, swaps: map[string]bool{}, wake: make(chan struct{}, 1)}
	p, err := newProfile(groups, d)
	if err != nil {
		return nil, err
	}
	p.listener.measure = opts.WebManager.ListenAddr != ""
	for _, ep := range p.remotes {
		ep.owner.measure = p.listener.measure
	}
	if len(groups) == 0 && (opts.ListenAddr != "" || opts.WriteTimeout != 0) {
		if err := p.configureListener(opts); err != nil {
			return nil, err
		}
	}
	if opts.ClientTimeout != 0 {
		p.listener.lease = opts.ClientTimeout
	}
	matched := false
	for _, g := range d.groups {
		g.bind.native.pinned = len(opts.ExcludedInterfaces) > 0
		g.destination = &target{text: g.primary, addr: netip.MustParseAddrPort(g.primary)}
		if len(groups) > 1 && opts.ListenAddr != g.primary && opts.DstAddr != g.primary {
			continue
		}
		matched = true
		if opts.DstAddr != "" {
			g.destination, err = d.target(opts.DstAddr)
			if err != nil {
				return nil, err
			}
		}
		g.bind.native.pinned = g.bind.native.pinned || opts.DstAddr != "" || len(opts.DstOverrides) > 0
		g.overrides = map[string]*target{}
		for _, o := range opts.DstOverrides {
			addr, err := d.target(o.DstAddr)
			if err != nil {
				return nil, err
			}
			g.overrides[o.IfName] = addr
		}
	}
	if !matched && len(groups) > 0 && (opts.DstAddr != "" || len(opts.DstOverrides) > 0) {
		return nil, errors.New("YAML destinations must select one automatically discovered peer; match its Endpoint with client.listenAddr or client.dstAddr")
	}
	return p, nil
}

func (d *discovery) target(text string) (*target, error) {
	if ap, err := netip.ParseAddrPort(text); err == nil {
		return &target{text: text, addr: netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())}, nil
	}
	if t := d.names[text]; t != nil {
		return t, nil
	}
	host, service, err := net.SplitHostPort(text)
	if err != nil || host == "" {
		return nil, fmt.Errorf("invalid destination %q", text)
	}
	port, err := strconv.ParseUint(service, 10, 16)
	if err != nil {
		return nil, fmt.Errorf("invalid port in %q", text)
	}
	t := &target{text: text, host: host, port: uint16(port)}
	d.names[text] = t
	return t, nil
}

// A missing DNS answer on one uplink must not delay discovery on the others.
func (d *discovery) resolve(ctx context.Context, t *target) {
	defer d.wg.Done()
	for ctx.Err() == nil {
		lookup, cancel := context.WithTimeout(ctx, 5*time.Second)
		ips, err := net.DefaultResolver.LookupNetIP(lookup, "ip", t.host)
		cancel()
		delay := time.Second
		if err == nil && len(ips) > 0 {
			d.mu.Lock()
			addr := ips[0].Unmap()
			for _, ip := range ips {
				if ip.Unmap() == t.addr.Addr() {
					addr = t.addr.Addr()
					break
				}
			}
			next := netip.AddrPortFrom(addr, t.port)
			if t.addr != next {
				t.addr = next
				d.changed()
			}
			d.mu.Unlock()
			delay = time.Minute
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
func (p *ProfileBind) SetTunnelName(name string) {
	if p.discovery != nil {
		p.discovery.mu.Lock()
		p.discovery.tunnel = name
		p.discovery.mu.Unlock()
	}
}

func (d *discovery) open() (conn.ReceiveFunc, error) {
	readers, err := newPathReaders()
	if err != nil {
		return nil, err
	}
	d.readers = readers
	d.stopWatching = watchChanges(d.changed)
	stop := make(chan struct{})
	d.stop = stop
	ctx, cancel := context.WithCancel(context.Background())
	d.cancel = cancel
	for _, t := range d.names {
		d.wg.Add(1)
		go d.resolve(ctx, t)
	}

	for _, g := range d.groups {
		b := g.bind
		b.mu.Lock()
		b.stop = stop
		b.done = make(chan struct{})
		go b.maintain(stop, b.done)
		b.mu.Unlock()
	}
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			d.scan(stop)
			select {
			case <-stop:
				return
			case <-ticker.C:
			case <-d.wake:
			}
		}
	}()
	return readers.receive, nil
}

func (d *discovery) close() {
	if d.stop == nil {
		return
	}
	d.cancel()
	d.stopWatching()
	close(d.stop)
	// Synchronize with reconciliation before shutting down its sockets.
	d.mu.Lock()
	for _, g := range d.groups {
		b := g.bind
		b.mu.Lock()
		for _, l := range b.links {
			l.path.failed.Store(true)
			d.readers.remove(l)
			l.path.Close()
		}
		b.links = nil
		b.pending = nil
		b.stop = nil
		b.mu.Unlock()
		<-b.done
	}
	d.mu.Unlock()
	d.wg.Wait()
	d.readers.close()
	d.stop = nil
}

func (d *discovery) setMark(mark uint32) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.mark = mark
	for _, g := range d.groups {
		for _, l := range g.bind.links {
			if err := l.path.setMark(mark); err != nil {
				return err
			}
		}
	}
	return nil
}

func (d *discovery) excluded(name string) bool {
	return slices.Contains(d.opts.ExcludedInterfaces, name) != d.swaps[name]
}

func (d *discovery) scan(stop chan struct{}) {
	all, err := d.enumerate()
	if err != nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	select {
	case <-stop:
		return
	default:
	}
	for _, g := range d.groups {
		d.reconcile(g, all)
	}
}

type pathSpec struct {
	name  string
	index int
	src   netip.Addr
	dst   netip.AddrPort
}

func (d *discovery) reconcile(g *remoteGroup, all []nic) {
	wanted := map[pathSpec]bool{}
	var order []pathSpec
	for _, i := range all {
		if i.name == d.tunnel || d.excluded(i.name) {
			continue
		}
		target := g.destination
		if o, ok := g.overrides[i.name]; ok {
			target = o
		}
		dst := target.addr
		if !dst.IsValid() {
			continue
		}
		for _, src := range i.addresses {
			if src.Is4() == dst.Addr().Is4() {
				s := pathSpec{i.name, i.index, src, dst}
				wanted[s] = true
				order = append(order, s)
				break
			}
		}
	}
	b := g.bind
	b.mu.Lock()
	b.native.pinned = g.destination.text != g.primary || len(g.overrides) > 0 || len(d.opts.ExcludedInterfaces) > 0 || len(d.swaps) > 0
	b.links = slices.DeleteFunc(b.links, func(l *link) bool {
		if wanted[l.path.spec] && !l.path.failed.Load() {
			delete(wanted, l.path.spec)
			return false
		}
		l.path.failed.Store(true)
		d.readers.remove(l)
		l.path.Close()
		return true
	})
	count := len(b.links)
	b.mu.Unlock()
	for _, s := range order {
		if !wanted[s] || count >= maxPaths {
			continue
		}
		path, err := openPhysical(context.Background(), s, d.mark, d.opts.WriteTimeout)
		if err != nil {
			continue
		}
		addr := &conn.StdNetEndpoint{AddrPort: s.dst}
		l := &link{opened: time.Now(), tx: path, path: path, remote: addr, addr: s.dst, end: &endpoint{b, addr, b.key}}
		// Stable per client and NIC across renumbering, fresh for each process.
		id := sha256.Sum256(append(append([]byte(nil), b.key[:]...), s.name...))
		copy(l.id[:], id[:len(protocol.PathID{})])
		if err := d.readers.add(b, l); err != nil {
			path.Close()
			continue
		}
		b.mu.Lock()
		b.links = append(b.links, l)
		b.tick(l, time.Now())
		b.mu.Unlock()
		count++

	}
}

func (d *discovery) changed() {
	select {
	case d.wake <- struct{}{}:
	default:
	}
}
