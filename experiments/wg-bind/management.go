package wgbind

import (
	"fmt"
	"github.com/porech/engarde/v2/internal/traffic"
	"io"
	"sync/atomic"
	"time"
)

func ListInterfaces(out io.Writer) error {
	list, err := interfaces()
	if err != nil {
		return err
	}
	for _, i := range list {
		fmt.Fprintln(out, i.name)
		for _, src := range i.addresses {
			fmt.Fprintf(out, "  Address: %s\n", src)
		}
	}
	return nil
}

type interfaceStatus struct {
	Name   string `json:"name"`
	Label  string `json:"label,omitempty"`
	Status string `json:"status"`
	Sender string `json:"senderAddress"`
	Dst    string `json:"dstAddress"`
	Last   *int64 `json:"last"`
}

type socketStatus struct {
	Address string `json:"address"`
	Last    *int64 `json:"last"`
}

type pathCounts struct{ tx, rx atomic.Uint64 }

type groupActivity struct {
	handshakeHistory
	sent, extraCopies atomic.Uint64
}

// Caller holds the profile lifecycle and discovery locks, as in ManagementStatus.
func (p *ProfileBind) replicationStatus(now time.Time) []traffic.Group {
	result := []traffic.Group{}
	for addr, ep := range p.remotes {
		b := ep.owner
		b.mu.RLock()
		g := traffic.NewGroup(addr.String(), b.clientGroup.sent.Load(), b.clientGroup.extraCopies.Load())
		for _, l := range b.links {
			name := "UDP"
			valid := now.Before(l.until)
			if l.path != nil {
				name = l.path.spec.name
				if label := p.discovery.opts.InterfaceLabels[name]; label != "" {
					name = label + " (" + name + ")"
				}
				valid = valid && !l.path.failed.Load()
			} else if l.localPort != 0 {
				name = fmt.Sprintf("UDP :%d", l.localPort)
			}
			g.AddPath(name, l.addr.String(), valid, l.counts.tx.Load(), l.counts.rx.Load())
		}
		b.mu.RUnlock()
		result = append(result, g)
	}
	b := p.listener
	b.mu.RLock()
	for key, routes := range b.groups {
		activity := b.activity[key]
		g := traffic.NewGroup(fmt.Sprintf("Incoming %x", key[:8]), activity.sent.Load(), activity.extraCopies.Load())
		for addr, r := range routes {
			g.AddPath("UDP", addr.String(), now.Before(r.until), r.counts.tx.Load(), r.counts.rx.Load())
		}
		result = append(result, g)
	}
	b.mu.RUnlock()
	traffic.Sort(result)
	return result
}

func age(unix int64) *int64 {
	if unix == 0 {
		return nil
	}
	v := time.Now().Unix() - unix
	return &v
}

func (p *ProfileBind) ManagementStatus() (map[string]any, error) {
	d := p.discovery
	p.lifecycle.Lock()
	defer p.lifecycle.Unlock()
	d.mu.Lock()
	defer d.mu.Unlock()
	state := map[string]any{"version": "Engarde v2", "description": d.opts.Description, "listenAddress": d.opts.ListenAddr}
	if p.listener.measure {
		state["replication"] = p.replicationStatus(time.Now())
	}
	if len(d.groups) == 0 && len(p.outgoing) == 0 {
		state["type"] = "server"
		state["dstAddress"] = d.tunnel
		if d.opts.ListenAddr == "" {
			state["listenAddress"] = fmt.Sprintf(":%d", p.port)
		}
		peers := []socketStatus{}
		b := p.listener
		b.mu.RLock()
		for a, r := range b.routes {
			if time.Now().Before(r.until) {
				peers = append(peers, socketStatus{a.String(), age(r.last.Load())})
			}
		}
		b.mu.RUnlock()
		state["sockets"] = peers
		return state, nil
	}
	state["type"] = "client"
	state["listenAddress"] = d.tunnel
	list, err := interfaces()
	if err != nil {
		return nil, err
	}
	rows := []interfaceStatus{}
	for _, i := range list {
		v := interfaceStatus{Name: i.name, Label: d.opts.InterfaceLabels[i.name], Status: "idle"}
		if len(i.addresses) > 0 {
			v.Sender = i.addresses[0].String()
		}
		if i.name == d.tunnel || d.excluded(i.name) {
			v.Status = "excluded"
		} else {
			for _, g := range d.groups {
				if v.Dst == "" {
					dst := g.destination
					if o, ok := g.overrides[i.name]; ok {
						dst = o
					}
					v.Dst = dst.text
				}
				b := g.bind
				b.mu.RLock()
				for _, l := range b.links {
					if l.path.spec.name == i.name && time.Now().Before(l.until) {
						v.Status = "active"
						v.Sender = l.path.spec.src.String()
						v.Dst = l.addr.String()
						v.Last = age(l.last.Load())
						break
					}
				}
				b.mu.RUnlock()
				if v.Status == "active" {
					break
				}
			}
		}
		rows = append(rows, v)
	}
	state["interfaces"] = rows
	return state, nil
}

func (p *ProfileBind) ChangeExclusion(op, name string) (string, error) {
	d := p.discovery
	d.mu.Lock()
	defer d.mu.Unlock()
	if op == "reset-exclusions" {
		clear(d.swaps)
	} else {
		if name == "" {
			return "", fmt.Errorf("missing interface")
		}
		switch op {
		case "include":
			if !d.excluded(name) {
				return "already-included", nil
			}
		case "exclude":
			if d.excluded(name) {
				return "already-excluded", nil
			}
		case "swap-exclusion":
		default:
			return "", fmt.Errorf("unknown operation")
		}
		if d.swaps[name] {
			delete(d.swaps, name)
		} else {
			d.swaps[name] = true
		}
	}
	d.changed()
	return "ok", nil
}
