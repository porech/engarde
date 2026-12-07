package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"io/ioutil"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/porech/engarde/v2/internal/protocol"
	log "github.com/sirupsen/logrus"
	"gopkg.in/yaml.v2"
)

type config struct {
	Client clientConfig `yaml:"client"`
}

type clientConfig struct {
	Description        string            `yaml:"description"`
	ListenAddr         string            `yaml:"listenAddr"`
	DstAddr            string            `yaml:"dstAddr"`
	WriteTimeout       time.Duration     `yaml:"writeTimeout"`
	ExcludedInterfaces []string          `yaml:"excludedInterfaces"`
	InterfaceLabels    map[string]string `yaml:"interfaceLabels"`
	DstOverrides       []dstOverride     `yaml:"dstOverrides"`
	WebManager         struct {
		ListenAddr string `yaml:"listenAddr"`
		Username   string `yaml:"username"`
		Password   string `yaml:"password"`
	} `yaml:"webManager"`
}

type dstOverride struct {
	IfName  string `yaml:"ifName"`
	DstAddr string `yaml:"dstAddr"`
}

type sendingRoutine struct {
	tx, rx     uint64
	SrcSock    *net.UDPConn
	SrcAddr    string
	DstAddr    *net.UDPAddr
	LastRec    int64
	validation validation
}

var sendingChannels map[string]*sendingRoutine
var clConfig clientConfig
var exclusionSwaps map[string]bool
var sendingChannelsMutex sync.RWMutex
var exclusionsMutex sync.RWMutex
var identity ed25519.PrivateKey
var publicID protocol.Key

// Protected by sendingChannelsMutex, together with the path states.
var localPeer *net.UDPAddr
var pending []byte
var packetsSent, extraCopies uint64

// Version is passed by the compiler
var Version = "UNOFFICIAL BUILD"

func handleErr(err error, msg string) {
	if err != nil {
		log.Fatal(msg+" | ", err)
	}
}

func isSwapped(name string) bool {
	exclusionsMutex.RLock()
	defer exclusionsMutex.RUnlock()
	return exclusionSwaps[name]
}

func isExcluded(name string) bool {
	for _, ifname := range clConfig.ExcludedInterfaces {
		if ifname == name {
			return !isSwapped(name)
		}
	}
	return isSwapped(name)
}

func swapExclusion(ifname string) {
	exclusionsMutex.Lock()
	defer exclusionsMutex.Unlock()
	if exclusionSwaps[ifname] {
		delete(exclusionSwaps, ifname)
	} else {
		exclusionSwaps[ifname] = true
	}
}

func isAddressAllowed(addr string) bool {
	// TODO: IPv6 support
	if strings.ContainsRune(addr, ':') {
		return false
	}
	ip := net.ParseIP(addr)
	disallowedNetworks := []string{
		"169.254.0.0/16",
		"127.0.0.0/8",
	}
	for _, disallowedNetwork := range disallowedNetworks {
		_, subnet, _ := net.ParseCIDR(disallowedNetwork)
		if subnet.Contains(ip) {
			return false
		}
	}
	return true
}

func getAddressByInterface(iface net.Interface) string {
	addrs, err := iface.Addrs()
	if err != nil {
		return ""
	}
	for _, addr := range addrs {
		splAddr := strings.Split(addr.String(), "/")[0]
		if isAddressAllowed(splAddr) {
			return splAddr
		}
	}
	return ""
}

func getDstByIfname(ifname string) string {
	for _, override := range clConfig.DstOverrides {
		if override.IfName == ifname {
			return override.DstAddr
		}
	}
	return clConfig.DstAddr
}

func listInterfaces() {
	interfaces, err := net.Interfaces()
	handleErr(err, "listInterfaces 1")
	for _, iface := range interfaces {
		ifname := iface.Name
		print("\r\n" + ifname + "\r\n")
		ifaddr := getAddressByInterface(iface)
		print("  Address: " + ifaddr + "\r\n")
	}
}

// Caller holds sendingChannelsMutex for writing.
func removeRoutine(ifname string) {
	sendingChannels[ifname].SrcSock.Close()
	delete(sendingChannels, ifname)
}

func updateAvailableInterfaces(wgSock *net.UDPConn) {
	for {
		interfaces, err := net.Interfaces()
		if err != nil {
			time.Sleep(1 * time.Second)
			continue
		}
		// Enumerating interfaces, resolving DNS and opening sockets may block.
		// Keep these operations outside the forwarding lock.
		available := make(map[string]string)
		for _, iface := range interfaces {
			if !isExcluded(iface.Name) {
				if address := getAddressByInterface(iface); address != "" {
					available[iface.Name] = address
				}
			}
		}
		sendingChannelsMutex.Lock()
		for name, r := range sendingChannels {
			if available[name] != r.SrcAddr {
				removeRoutine(name)
			} else {
				delete(available, name)
			}
		}
		sendingChannelsMutex.Unlock()
		for name, address := range available {
			createSendThread(name, address, wgSock)
		}
		time.Sleep(1 * time.Second)
	}
}

func createSendThread(ifname, sourceAddr string, wgSock *net.UDPConn) {
	dst := getDstByIfname(ifname)
	dstAddr, err := net.ResolveUDPAddr("udp4", dst)
	if err != nil {
		log.Error("Can't resolve destination address '" + dst + "' for interface '" + ifname + "', not using it")
		return
	}
	srcAddr, err := net.ResolveUDPAddr("udp4", sourceAddr+":0")
	if err != nil {
		log.Error("Can't resolve source address '" + sourceAddr + "' for interface '" + ifname + "', not using it")
		return
	}
	sock, err := udpConn(srcAddr, ifname)
	if err != nil {
		log.Error("Can't create socket for address '" + sourceAddr + "' on interface '" + ifname + "', not using it")
		return
	}

	routine := &sendingRoutine{SrcSock: sock, SrcAddr: sourceAddr, DstAddr: dstAddr}
	sendingChannelsMutex.Lock()
	sendingChannels[ifname] = routine
	sendingChannelsMutex.Unlock()
	go runPath(ifname, routine, wgSock)
}

func printVersion() {
	if Version != "" {
		print("engarde-client (protocol v2) ver. " + Version + "\r\n")
	}
}

func main() {
	var genconfig config
	var configName string
	if len(os.Args) > 1 {
		configName = os.Args[1]
	} else {
		configName = "engarde.yml"
	}

	printVersion()

	// If flag is -v, exit after printing version
	if configName == "-v" {
		return
	}

	if configName == "list-interfaces" {
		listInterfaces()
		return
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	handleErr(err, "Generating temporary client identity")
	copy(publicID[:], pub)
	identity = priv

	yamlFile, err := ioutil.ReadFile(configName)
	handleErr(err, "Reading config file "+configName+" failed")
	err = yaml.Unmarshal(yamlFile, &genconfig)
	handleErr(err, "Parsing config file failed")
	clConfig = genconfig.Client
	if clConfig.Description != "" {
		log.Info(clConfig.Description)
	}

	if clConfig.ListenAddr == "" {
		log.Fatal("No listenAddr specified.")
	}

	if clConfig.DstAddr == "" {
		log.Fatal("No dstAddr specified.")
	}

	if clConfig.WriteTimeout == 0 {
		clConfig.WriteTimeout = 10
	}
	exclusionSwaps = make(map[string]bool)

	sendingChannels = make(map[string]*sendingRoutine)

	WireguardListenAddr, err := net.ResolveUDPAddr("udp4", clConfig.ListenAddr)
	handleErr(err, "main 1")
	WireguardSocket, err := net.ListenUDP("udp", WireguardListenAddr)
	handleErr(err, "main 2")
	log.Info("Listening on " + clConfig.ListenAddr)

	if clConfig.WebManager.ListenAddr != "" {
		go webserver(clConfig.WebManager.ListenAddr, clConfig.WebManager.Username, clConfig.WebManager.Password)
	}
	go updateAvailableInterfaces(WireguardSocket)
	receiveFromWireguard(WireguardSocket)
}
