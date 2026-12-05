//go:build headless
// +build headless

package main

import log "github.com/sirupsen/logrus"

func webserver(_, _, _ string) {
	log.Warn("Web manager disabled in this headless build")
}
