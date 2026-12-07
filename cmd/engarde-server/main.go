package main

import (
	"crypto/rand"
	"math"
	"net"
	"os"
	"time"

	"github.com/porech/engarde/v2/internal/protocol"
	log "github.com/sirupsen/logrus"
	"gopkg.in/yaml.v2"
)

type config struct {
	Server serverConfig `yaml:"server"`
}

type serverConfig struct {
	Description   string        `yaml:"description"`
	ListenAddr    string        `yaml:"listenAddr"`
	DstAddr       string        `yaml:"dstAddr"`
	WriteTimeout  time.Duration `yaml:"writeTimeout"`
	ClientTimeout int64         `yaml:"clientTimeout"`
	WebManager    struct {
		ListenAddr string `yaml:"listenAddr"`
		Username   string `yaml:"username"`
		Password   string `yaml:"password"`
	} `yaml:"webManager"`
}

var router *relay
var srConfig serverConfig

// Version is passed by the compiler
var Version = "UNOFFICIAL BUILD"

func handleErr(err error, msg string) {
	if err != nil {
		log.Fatal(msg+" | ", err)
	}
}

func printVersion() {
	if Version != "" {
		print("engarde-server (protocol v2) ver. " + Version + "\r\n")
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

	yamlFile, err := os.ReadFile(configName)
	handleErr(err, "Reading config file "+configName+" failed")
	err = yaml.Unmarshal(yamlFile, &genconfig)
	handleErr(err, "Parsing config file failed")
	srConfig = genconfig.Server
	if srConfig.Description != "" {
		log.Info(srConfig.Description)
	}

	if srConfig.ListenAddr == "" {
		log.Fatal("No listenAddr specified.")
	}

	if srConfig.DstAddr == "" {
		log.Fatal("No dstAddr specified.")
	}
	if srConfig.ClientTimeout == 0 {
		srConfig.ClientTimeout = 30
	}
	if srConfig.WriteTimeout == 0 {
		srConfig.WriteTimeout = 10
	}

	if srConfig.ClientTimeout < 1 || srConfig.ClientTimeout > math.MaxUint32 {
		log.Fatal("clientTimeout must be a positive uint32 in seconds")
	}
	WireguardAddr, err := net.ResolveUDPAddr("udp4", srConfig.DstAddr)
	handleErr(err, "Cannot resolve destination address")
	ClientsListenAddr, err := net.ResolveUDPAddr("udp4", srConfig.ListenAddr)
	handleErr(err, "Cannot resolve listen address")
	ClientSocket, err := net.ListenUDP("udp4", ClientsListenAddr)
	handleErr(err, "Cannot create listen socket")
	log.Info("Listening on " + srConfig.ListenAddr)

	var secret protocol.Secret
	_, err = rand.Read(secret[:])
	handleErr(err, "Generating path-cookie secret")
	router = newRelay(ClientSocket, WireguardAddr, secret, uint32(srConfig.ClientTimeout), srConfig.WriteTimeout*time.Millisecond)
	if srConfig.WebManager.ListenAddr != "" {
		router.measure = true
		go webserver(srConfig.WebManager.ListenAddr, srConfig.WebManager.Username, srConfig.WebManager.Password)
	}
	handleErr(router.serve(), "Reading client socket")
}
