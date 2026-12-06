package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	wgbind "github.com/porech/engarde/v2/experiments/wg-bind"
	"gopkg.in/yaml.v2"
)

type settings struct {
	Client wgbind.Options `yaml:"client"`
	Server wgbind.Options `yaml:"server"`
}

func (s settings) role(groups [][]string) wgbind.Options {
	if len(groups) > 0 {
		return s.Client
	}
	return s.Server
}

func readSettings(path string) (settings, error) {
	var s settings
	if path == "" {
		return s, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return s, err
	}
	if err = yaml.Unmarshal(data, &s); err != nil {
		return s, errors.New("invalid Engarde YAML configuration")
	}
	if s.Server.ClientTimeout == 0 {
		s.Server.ClientTimeout = 30
	}
	return s, nil
}

func settingsPath(profile, explicit string) (string, error) {
	if explicit != "" {
		return filepath.Abs(explicit)
	}
	if runtime.GOOS != "windows" && filepath.Base(profile) == profile && !strings.HasSuffix(profile, ".conf") {
		for _, dir := range []string{"/etc/wireguard", "/usr/local/etc/wireguard"} {
			p := filepath.Join(dir, profile+".conf")
			if _, err := os.Stat(p); err == nil {
				profile = p
				break
			}
		}
	}
	for _, p := range []string{strings.TrimSuffix(profile, filepath.Ext(profile)) + ".yml", filepath.Join(filepath.Dir(profile), "engarde.yml")} {
		if _, err := os.Stat(p); err == nil {
			return filepath.Abs(p)
		} else if !os.IsNotExist(err) {
			return "", err
		}
	}
	return "", nil
}
