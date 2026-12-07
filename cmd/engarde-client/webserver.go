//go:build !headless
// +build !headless

package main

import (
	"crypto/subtle"
	"encoding/json"
	"io"
	"io/fs"
	"net"
	"net/http"
	"time"

	"github.com/porech/engarde/v2/internal/assets"
	"github.com/porech/engarde/v2/internal/traffic"
	log "github.com/sirupsen/logrus"
)

type webInterface struct {
	Name          string `json:"name"`
	Label         string `json:"label,omitempty"`
	Status        string `json:"status"`
	SenderAddress string `json:"senderAddress"`
	DstAddress    string `json:"dstAddress"`
	Last          *int64 `json:"last"`
}

func getLabelByIfname(ifname string) string {
	if clConfig.InterfaceLabels != nil {
		if label, ok := clConfig.InterfaceLabels[ifname]; ok {
			return label
		}
	}
	return ""
}

func webBasicAuth(handler http.HandlerFunc, username, password, realm string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if username != "" && password != "" {
			user, pass, ok := r.BasicAuth()

			if !ok || subtle.ConstantTimeCompare([]byte(user), []byte(username)) != 1 || subtle.ConstantTimeCompare([]byte(pass), []byte(password)) != 1 {
				w.Header().Set("WWW-Authenticate", `Basic realm="`+realm+`"`)
				w.WriteHeader(401)
				w.Write([]byte("Unauthorized.\n"))
				return
			}
		}
		handler(w, r)
	}
}

func webHandleFileServer(webFS fs.FS) http.HandlerFunc {
	fs := http.FileServer(http.FS(webFS))
	return func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/" {
			index, err := webFS.Open("index.html")
			if err != nil {
				http.NotFound(w, req)
				return
			}
			defer index.Close()
			content, err := io.ReadAll(index)
			if err != nil {
				http.NotFound(w, req)
				return
			}
			w.WriteHeader(200)
			w.Write(content)
			return
		}
		fs.ServeHTTP(w, req)
	}
}

func webGetList(w http.ResponseWriter, r *http.Request) {
	rspInterfaces := []webInterface{}
	interfaces, err := net.Interfaces()
	if err != nil {
		w.WriteHeader(500)
		w.Write([]byte("Internal server error"))
		return
	}
	for _, iface := range interfaces {
		ifname := iface.Name
		address := getAddressByInterface(iface)
		label := getLabelByIfname(ifname)

		if isExcluded(ifname) {
			rspIface := webInterface{
				Name:          ifname,
				Label:         label,
				Status:        "excluded",
				SenderAddress: address,
			}
			rspInterfaces = append(rspInterfaces, rspIface)
			continue
		}

		sendingChannelsMutex.RLock()
		routine := sendingChannels[ifname]
		if routine != nil && time.Now().Before(routine.validation.until) {
			respLast := time.Now().Unix() - routine.LastRec
			rspIface := webInterface{
				Name:          ifname,
				Label:         label,
				Status:        "active",
				SenderAddress: address,
				DstAddress:    getDstByIfname(ifname),
			}
			if routine.LastRec > 0 {
				rspIface.Last = &respLast
			}
			sendingChannelsMutex.RUnlock()
			rspInterfaces = append(rspInterfaces, rspIface)
			continue
		} else {
			sendingChannelsMutex.RUnlock()
			rspIface := webInterface{
				Name:          ifname,
				Label:         label,
				Status:        "idle",
				SenderAddress: address,
				DstAddress:    getDstByIfname(ifname),
			}
			rspInterfaces = append(rspInterfaces, rspIface)
			continue
		}
	}
	sendingChannelsMutex.RLock()
	group := traffic.NewGroup(clConfig.DstAddr, packetsSent, extraCopies)
	for name, r := range sendingChannels {
		label := getLabelByIfname(name)
		if label != "" {
			name = label + " (" + name + ")"
		}
		group.AddPath(name, r.DstAddr.String(), time.Now().Before(r.validation.until), r.tx, r.rx)
	}
	sendingChannelsMutex.RUnlock()
	groups := []traffic.Group{group}
	traffic.Sort(groups)
	rspObject := struct {
		Replication   []traffic.Group `json:"replication"`
		Type          string          `json:"type"`
		Version       string          `json:"version"`
		Description   string          `json:"description"`
		ListenAddress string          `json:"listenAddress"`
		Interfaces    []webInterface  `json:"interfaces"`
	}{groups, "client", Version, clConfig.Description, clConfig.ListenAddr, rspInterfaces}
	rspJSON, err := json.Marshal(rspObject)
	if err != nil {
		w.WriteHeader(500)
		w.Write([]byte("Internal server error"))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(200)
	w.Write(rspJSON)
}

func webResetExclusions(w http.ResponseWriter, r *http.Request) {
	exclusionsMutex.Lock()
	exclusionSwaps = make(map[string]bool)
	exclusionsMutex.Unlock()
	rsp, err := json.Marshal(struct {
		Status string `json:"status"`
	}{"ok"})
	if err != nil {
		w.WriteHeader(500)
		w.Write([]byte("Internal server error"))
		return
	}
	w.WriteHeader(200)
	w.Write(rsp)
}

func webSwapExclusion(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		w.WriteHeader(500)
		w.Write([]byte("Internal server error"))
		return
	}
	var req struct {
		Iface string `json:"interface"`
	}
	err = json.Unmarshal(body, &req)
	if err != nil {
		w.WriteHeader(500)
		w.Write([]byte("Internal server error"))
		return
	}
	swapExclusion(req.Iface)
	rsp, err := json.Marshal(struct {
		Status string `json:"status"`
	}{"ok"})
	if err != nil {
		w.WriteHeader(500)
		w.Write([]byte("Internal server error"))
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(200)
	w.Write(rsp)
}

func webInclude(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		w.WriteHeader(500)
		w.Write([]byte("Internal server error"))
		return
	}
	var req struct {
		Iface string `json:"interface"`
	}
	err = json.Unmarshal(body, &req)
	if err != nil {
		w.WriteHeader(500)
		w.Write([]byte("Internal server error"))
		return
	}
	var rsp []byte
	if isExcluded(req.Iface) {
		swapExclusion(req.Iface)
		rsp, err = json.Marshal(struct {
			Status string `json:"status"`
		}{"ok"})
	} else {
		rsp, err = json.Marshal(struct {
			Status string `json:"status"`
		}{"already-included"})
	}
	if err != nil {
		w.WriteHeader(500)
		w.Write([]byte("Internal server error"))
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(200)
	w.Write(rsp)
}

func webExclude(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		w.WriteHeader(500)
		w.Write([]byte("Internal server error"))
		return
	}
	var req struct {
		Iface string `json:"interface"`
	}
	err = json.Unmarshal(body, &req)
	if err != nil {
		w.WriteHeader(500)
		w.Write([]byte("Internal server error"))
		return
	}
	var rsp []byte
	if !isExcluded(req.Iface) {
		swapExclusion(req.Iface)
		rsp, err = json.Marshal(struct {
			Status string `json:"status"`
		}{"ok"})
	} else {
		rsp, err = json.Marshal(struct {
			Status string `json:"status"`
		}{"already-excluded"})
	}
	if err != nil {
		w.WriteHeader(500)
		w.Write([]byte("Internal server error"))
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(200)
	w.Write(rsp)
}

func webserver(listenAddr, username, password string) {
	for {
		realm := "engarde"
		webFS := assets.GetWebFS()
		http.HandleFunc("/", webBasicAuth(webHandleFileServer(webFS), username, password, realm))
		http.HandleFunc("/api/v1/get-list", NoCache(webBasicAuth(webGetList, username, password, realm)))
		http.HandleFunc("/api/v1/include", NoCache(webBasicAuth(webInclude, username, password, realm)))
		http.HandleFunc("/api/v1/exclude", NoCache(webBasicAuth(webExclude, username, password, realm)))
		http.HandleFunc("/api/v1/swap-exclusion", NoCache(webBasicAuth(webSwapExclusion, username, password, realm)))
		http.HandleFunc("/api/v1/reset-exclusions", NoCache(webBasicAuth(webResetExclusions, username, password, realm)))
		log.Info("Management webserver listening on " + listenAddr)
		if err := http.ListenAndServe(listenAddr, nil); err != nil {
			log.Error(err)
			time.Sleep(1 * time.Second)
		}
	}
}
