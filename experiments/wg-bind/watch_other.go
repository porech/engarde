//go:build !linux && !windows

package wgbind

func watchChanges(func()) func() { return func() {} }
