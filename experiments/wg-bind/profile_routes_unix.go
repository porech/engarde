//go:build !windows

package wgbind

type platformRoutes struct{}

func (*ProfileBind) applyRoutes() error { return nil }
