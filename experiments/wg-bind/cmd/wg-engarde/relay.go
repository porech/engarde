package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

func relay(args []string) error {
	if len(args) == 0 || (args[0] != "client" && args[0] != "server") {
		return errors.New("usage: wg-engarde relay client|server [existing relay arguments]")
	}
	name := "engarde-" + args[0]
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	program := filepath.Join(filepath.Dir(exe), name)
	if _, err := os.Stat(program); os.IsNotExist(err) {
		program, err = exec.LookPath(name)
		if err != nil {
			return fmt.Errorf("install %s next to wg-engarde or on PATH: %w", name, err)
		}
	}
	return runRelay(program, args[1:])
}
