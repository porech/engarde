package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"
)

// Save live WireGuard keys, routes, etc. Preserve configured Engarde peer
// destinations: a learned NAT tuple is not a new outgoing peer definition.
func saveEndpoints(profile string, live io.Reader, out io.Writer) error {
	f, err := os.Open(profile)
	if err != nil {
		return err
	}
	defer f.Close()
	endpoints := map[string]string{}
	visit := func(r io.Reader, emit func([]string) error) error {
		scanner := bufio.NewScanner(r)
		scanner.Buffer(make([]byte, 4096), 4<<20)
		var lines []string
		for scanner.Scan() {
			line := scanner.Text()
			code, _, _ := strings.Cut(line, "#")
			if strings.HasPrefix(strings.TrimSpace(code), "[") && len(lines) > 0 {
				if err := emit(lines); err != nil {
					return err
				}
				lines = nil
			}
			lines = append(lines, line)
		}
		if err := scanner.Err(); err != nil {
			return err
		}
		return emit(lines)
	}
	field := func(line string) (string, string) {
		code, _, _ := strings.Cut(line, "#")
		k, v, _ := strings.Cut(code, "=")
		return strings.ToLower(strings.TrimSpace(k)), strings.TrimSpace(v)
	}
	keyOf := func(lines []string) string {
		if len(lines) == 0 {
			return ""
		}
		head, _ := field(lines[0])
		if head != "[peer]" {
			return ""
		}
		for _, s := range lines {
			k, v := field(s)
			if k == "publickey" {
				return v
			}
		}
		return ""
	}
	if err = visit(f, func(lines []string) error {
		if pub := keyOf(lines); pub != "" {
			for _, s := range lines {
				k, v := field(s)
				if k == "endpoint" {
					endpoints[pub] = v
				}
			}
		}
		return nil
	}); err != nil {
		return err
	}
	return visit(live, func(lines []string) error {
		pub := keyOf(lines)
		for _, line := range lines {
			k, _ := field(line)
			if pub != "" && k == "endpoint" {
				continue
			}
			if _, err := fmt.Fprintln(out, line); err != nil {
				return err
			}
			if pub != "" && k == "publickey" && endpoints[pub] != "" {
				if _, err := fmt.Fprintln(out, "Endpoint = "+endpoints[pub]); err != nil {
					return err
				}
			}
		}
		return nil
	})
}
