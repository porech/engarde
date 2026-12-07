package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var interfaceName = regexp.MustCompile(`^[a-zA-Z0-9_=+.-]{1,15}$`)

func validName(s string) bool { return interfaceName.MatchString(s) && s != "." && s != ".." }

type extraPaths []string

func (p *extraPaths) String() string     { return strings.Join(*p, ",") }
func (p *extraPaths) Set(s string) error { *p = append(*p, s); return nil }

func numericEndpoint(s string) (string, error) {
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.String(), nil
	}
	host, port, err := net.SplitHostPort(s)
	if err != nil || host == "" {
		return "", fmt.Errorf("invalid endpoint %q", s)
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil {
		return "", fmt.Errorf("invalid UDP port in %q", s)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return "", err
	}
	if len(ips) == 0 {
		return "", fmt.Errorf("no address for %q", host)
	}
	return netip.AddrPortFrom(ips[0].Unmap(), uint16(n)).String(), nil
}

// wg and the Bind must see the same numeric endpoint even with round-robin DNS.
// All other WireGuard fields are left to the platform's WireGuard parser.
func normalize(r io.Reader, w io.Writer) ([]string, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 4096), 4<<20)
	var endpoints []string
	peer := false
	for scanner.Scan() {
		line := scanner.Text()
		code, _, _ := strings.Cut(line, "#")
		code = strings.TrimSpace(code)
		if strings.HasPrefix(code, "[") {
			peer = strings.EqualFold(code, "[Peer]")
		}
		key, value, found := strings.Cut(code, "=")
		if peer && found && strings.EqualFold(strings.TrimSpace(key), "Endpoint") {
			addr, err := numericEndpoint(strings.TrimSpace(value))
			if err != nil {
				return nil, err
			}
			line = "Endpoint = " + addr
			endpoints = append(endpoints, addr)
		}
		if _, err := fmt.Fprintln(w, line); err != nil {
			return nil, err
		}
	}
	return endpoints, scanner.Err()
}

func pathGroups(endpoints []string, extra []string) ([][]string, error) {
	var groups [][]string
	index := make(map[string]int)
	shared := make(map[string]bool)
	for _, ep := range endpoints {
		if _, ok := index[ep]; ok {
			shared[ep] = true
		}
		index[ep] = len(groups)
		groups = append(groups, []string{ep})
	}
	for _, spec := range extra {
		var group int
		if primary, path, explicit := strings.Cut(spec, "="); explicit {
			addr, err := numericEndpoint(primary)
			if err != nil {
				return nil, err
			}
			if shared[addr] {
				return nil, fmt.Errorf("extra path is ambiguous for shared endpoint %s", addr)
			}
			var ok bool
			group, ok = index[addr]
			if !ok {
				return nil, fmt.Errorf("primary endpoint %s is absent from the profile", addr)
			}
			spec = path
		} else if len(groups) != 1 {
			return nil, errors.New("associate --extra-path with a configured peer using PRIMARY=PATH")
		}
		remote, port, hasPort := strings.Cut(spec, "@")
		addr, err := numericEndpoint(remote)
		if err != nil {
			return nil, err
		}
		if hasPort {
			addr += "@" + port
		}
		groups[group] = append(groups[group], addr)
	}
	return groups, nil
}

func manage(action string, args []string) error {
	flags := flag.NewFlagSet(action, flag.ContinueOnError)
	var extra extraPaths
	var config string
	if action == "up" {
		flags.StringVar(&config, "engarde-config", "", "Engarde YAML settings (default: PROFILE.yml or adjacent engarde.yml)")
		flags.Var(&extra, "extra-path", "additional server IP:port[@localPort] (prefix with PRIMARY= for multiple peers)")
	}
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 1 {
		return fmt.Errorf("usage: wg-engarde %s [options] PROFILE.conf", action)
	}
	path := flags.Arg(0)
	name := strings.TrimSuffix(filepath.Base(path), ".conf")
	if !validName(name) {
		return errors.New("profile name must be a valid interface name of at most 15 characters")
	}
	if action == "up" {
		var err error
		config, err = settingsPath(path, config)
		if err != nil {
			return err
		}
	}
	return managePlatform(action, path, name, extra, config)
}

func usage() {
	fmt.Fprintln(os.Stderr, `Usage:
  wg-engarde list-interfaces
  wg-engarde up [--engarde-config FILE.yml] [--extra-path [PRIMARY=]HOST:PORT[@localPort]] PROFILE.conf
  wg-engarde down PROFILE.conf
  wg-engarde status PROFILE.conf
  wg-engarde relay client|server [relay-config.yml]
  wg-engarde [-paths HOST:PORT,...] INTERFACE

Use engarde-client and engarde-server for relay mode with an external WireGuard device.`)
}
