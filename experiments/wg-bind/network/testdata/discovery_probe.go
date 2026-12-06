// HTTP probe for profile.sh. Cross-compile to use on routers without Python.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"
)

func main() {
	op, name := os.Args[1], os.Args[2]
	server := op == "server" || op == "absent"
	base := "http://127.0.0.1:19382/api/v1/"
	if server {
		base = "http://127.0.0.1:19383/api/v1/"
	}
	client := http.Client{Timeout: 2 * time.Second}
	call := func(path string, mutate bool, out any) {
		var body bytes.Buffer
		method := "GET"
		if mutate {
			method = "POST"
			json.NewEncoder(&body).Encode(map[string]string{"interface": name})
		}
		req, err := http.NewRequest(method, base+path, &body)
		if err != nil {
			log.Fatal(err)
		}
		req.SetBasicAuth("lab", "lab")
		resp, err := client.Do(req)
		if err != nil {
			log.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			log.Fatal(path, ": ", resp.Status)
		}
		if err = json.NewDecoder(resp.Body).Decode(out); err != nil {
			log.Fatal(err)
		}
	}
	if op != "wait" && !server {
		var data struct{ Status string }
		call(op, op != "reset-exclusions", &data)
		if data.Status != "ok" {
			log.Fatal(data)
		}
		return
	}
	for i := 0; i < 100; i++ {
		var data struct {
			Sockets    []struct{ Address string }
			Interfaces []struct{ Name, Status, Label string }
		}
		call("get-list", false, &data)
		if server {
			found := false
			for _, r := range data.Sockets {
				if strings.HasPrefix(r.Address, name+":") {
					found = true
				}
			}
			if found == (op == "server") {
				return
			}
		} else {
			for _, r := range data.Interfaces {
				if r.Name == name && r.Status == os.Args[3] {
					if strings.HasPrefix(name, "eb") && r.Label != "Backup" {
						log.Fatal("missing label")
					}
					return
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	log.Fatal(fmt.Sprintf("timeout waiting for %s %s", op, name))
}
