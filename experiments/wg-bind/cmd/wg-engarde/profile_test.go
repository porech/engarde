package main

import (
	"bytes"
	"io"
	"net"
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
