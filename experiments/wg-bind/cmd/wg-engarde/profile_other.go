//go:build !linux && !darwin && !windows

package main

import (
	"fmt"
	"os"
	"runtime"
	"syscall"
)

func internalCommand([]string) (bool, error) { return false, nil }
func managePlatform(action, path, name string, extra extraPaths, config string) error {
	return fmt.Errorf("managed profiles are unavailable on %s; use foreground device or relay mode", runtime.GOOS)
}
func runRelay(program string, args []string) error {
	return syscall.Exec(program, append([]string{program}, args...), os.Environ())
}
