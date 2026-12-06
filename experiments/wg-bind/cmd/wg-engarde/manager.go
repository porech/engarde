package main

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	wgbind "github.com/porech/engarde/v2/experiments/wg-bind"
)

func managerHandler(b *wgbind.ProfileBind, o wgbind.WebOptions, assets http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/", assets)
	mux.HandleFunc("GET /api/v1/get-list", func(w http.ResponseWriter, r *http.Request) {
		data, err := b.ManagementStatus()
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		json.NewEncoder(w).Encode(data)
	})
	for _, op := range []string{"include", "exclude", "swap-exclusion", "reset-exclusions"} {
		handle := func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				Interface string `json:"interface"`
			}
			if op != "reset-exclusions" {
				if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
					http.Error(w, "invalid interface", 400)
					return
				}
			}
			result, err := b.ChangeExclusion(op, req.Interface)
			if err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			json.NewEncoder(w).Encode(map[string]string{"status": result})
		}
		mux.HandleFunc("POST /api/v1/"+op, handle)
		if op == "reset-exclusions" {
			mux.HandleFunc("GET /api/v1/"+op, handle)
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if o.Username != "" || o.Password != "" {
			u, p, ok := r.BasicAuth()
			if !ok || subtle.ConstantTimeCompare([]byte(u), []byte(o.Username)) != 1 || subtle.ConstantTimeCompare([]byte(p), []byte(o.Password)) != 1 {
				w.Header().Set("WWW-Authenticate", `Basic realm="engarde"`)
				http.Error(w, "Unauthorized", 401)
				return
			}
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", "application/json")
		}
		mux.ServeHTTP(w, r)
	})
}

func startManager(b *wgbind.ProfileBind, o wgbind.WebOptions) (func(), error) {
	if o.ListenAddr == "" {
		return func() {}, nil
	}
	assets, err := webAssets()
	if err != nil {
		return nil, err
	}
	if assets == nil {
		return func() {}, nil
	}
	if (o.Username == "") != (o.Password == "") {
		return nil, fmt.Errorf("webManager requires both username and password when using authentication")
	}
	l, err := net.Listen("tcp", o.ListenAddr)
	if err != nil {
		return nil, err
	}
	s := &http.Server{Handler: managerHandler(b, o, assets), ReadHeaderTimeout: 5 * time.Second}
	go s.Serve(l)
	return func() { s.Close() }, nil
}
