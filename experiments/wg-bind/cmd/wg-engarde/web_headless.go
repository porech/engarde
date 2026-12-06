//go:build headless

package main

import (
	"log"
	"net/http"
)

func webAssets() (http.Handler, error) {
	log.Print("Web manager disabled in this headless build")
	return nil, nil
}
