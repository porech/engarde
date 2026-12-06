package main

import (
	"bytes"
	wgbind "github.com/porech/engarde/v2/experiments/wg-bind"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestProfileEndpoints(t *testing.T) {
	const input = "[Interface]\nMTU = 1350 # keep\n[Peer]\nEndpoint = [2001:0db8::1]:51820 # v6\n[Peer]\nEndpoint = 192.0.2.1:42\n"
	var out bytes.Buffer
	got, err := normalize(strings.NewReader(input), &out)
	want := []string{"[2001:db8::1]:51820", "192.0.2.1:42"}
	if err != nil || !reflect.DeepEqual(got, want) || !strings.Contains(out.String(), "MTU = 1350 # keep") {
		t.Fatalf("profile normalization: %v, %v", got, err)
	}
	groups, err := pathGroups(got, []string{"192.0.2.1:42=198.51.100.1:42@5000"})
	if err != nil || !reflect.DeepEqual(groups, [][]string{{want[0]}, {want[1], "198.51.100.1:42@5000"}}) {
		t.Fatalf("groups: %v, %v", groups, err)
	}
	for _, spec := range []string{"198.51.100.1:42", "192.0.2.9:42=198.51.100.1:42"} {
		if _, err := pathGroups(got, []string{spec}); err == nil {
			t.Fatalf("accepted ambiguous or unknown primary: %s", spec)
		}
	}
}

func TestStatusExcludesSecrets(t *testing.T) {
	client, server := net.Pipe()
	go func() {
		defer server.Close()
		req := make([]byte, len("get=1\n\n"))
		if _, err := io.ReadFull(server, req); err == nil && string(req) == "get=1\n\n" {
			io.WriteString(server, "private_key=private\npreshared_key=preshared\nlisten_port=51820\nerrno=0\n\n")
		}
	}()
	var out bytes.Buffer
	if err := showStatus(client, "example", &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "51820") || strings.Contains(out.String(), "private") || strings.Contains(out.String(), "preshared") {
		t.Fatal("unexpected public status fields")
	}
}

func TestSaveKeepsConfiguredDestinations(t *testing.T) {
	profile := filepath.Join(t.TempDir(), "example.conf")
	if err := os.WriteFile(profile, []byte("[Peer]\nPublicKey = A\nEndpoint = wg.example:51820\n[Peer]\nPublicKey = B\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	live := "[Peer]\nPublicKey = A\nEndpoint = 192.0.2.1:20\n[Peer]\nPublicKey = B\nEndpoint = 192.0.2.8:22\nAllowedIPs = 10.1.1.1/32\n"
	if err := saveEndpoints(profile, strings.NewReader(live), &out); err != nil {
		t.Fatal(err)
	}
	if strings.Count(out.String(), "Endpoint") != 1 || !strings.Contains(out.String(), "wg.example:51820") || !strings.Contains(out.String(), "10.1.1.1/32") {
		t.Fatal("learned endpoints must not turn passive peers into active profiles")
	}
}

func TestManagerSettingsAndAuth(t *testing.T) {
	dir := t.TempDir()
	profile := filepath.Join(dir, "office.conf")
	fallback := filepath.Join(dir, "engarde.yml")
	if err := os.WriteFile(fallback, []byte("client:\n  description: portable\n  interfaceLabels: {wan0: Primary}\n  webManager: {username: user, password: sample}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	path, err := settingsPath(profile, "")
	if err != nil || path != fallback {
		t.Fatal("missing fallback", err)
	}
	cfg, err := readSettings(path)
	if err != nil || cfg.Client.InterfaceLabels["wan0"] != "Primary" {
		t.Fatal("invalid migration", err)
	}
	side := filepath.Join(dir, "office.yml")
	if err = os.WriteFile(side, nil, 0600); err != nil {
		t.Fatal(err)
	}
	path, err = settingsPath(profile, "")
	if err != nil || path != side {
		t.Fatal("named profile must win")
	}
	b, err := wgbind.NewManaged(nil, cfg.Server)
	if err != nil {
		t.Fatal(err)
	}
	h := managerHandler(b, cfg.Client.WebManager, http.NotFoundHandler())
	for _, login := range []bool{false, true} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/get-list", nil)
		if login {
			req.SetBasicAuth("user", "sample")
		}
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		if login {
			if res.Code != 200 || !strings.Contains(res.Body.String(), `"sockets":[]`) {
				t.Fatal("missing server snapshot")
			}
		} else if res.Code != 401 {
			t.Fatal("expected 401")
		}
	}
}
