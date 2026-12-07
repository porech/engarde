// Package traffic describes the replication counters served by the web manager.
package traffic

import "sort"

type Path struct {
	Name      string `json:"name"`
	Address   string `json:"address"`
	Validated bool   `json:"validated"`
	TX        uint64 `json:"tx"`
	RX        uint64 `json:"rx"`
}

type Group struct {
	Name        string `json:"name"`
	Validated   int    `json:"validated"`
	Sent        uint64 `json:"sent"`
	ExtraCopies uint64 `json:"extraCopies"`
	Paths       []Path `json:"paths"`
}

func NewGroup(name string, sent, extra uint64) Group {
	return Group{Name: name, Sent: sent, ExtraCopies: extra, Paths: []Path{}}
}

func (g *Group) AddPath(name, address string, valid bool, tx, rx uint64) {
	if valid {
		g.Validated++
	}
	g.Paths = append(g.Paths, Path{name, address, valid, tx, rx})
}

func Sort(groups []Group) {
	sort.Slice(groups, func(i, j int) bool { return groups[i].Name < groups[j].Name })
	for _, g := range groups {
		sort.Slice(g.Paths, func(i, j int) bool {
			if g.Paths[i].Name != g.Paths[j].Name {
				return g.Paths[i].Name < g.Paths[j].Name
			}
			return g.Paths[i].Address < g.Paths[j].Address
		})
	}
}
