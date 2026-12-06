//go:build !headless

package main

import (
	"net/http"

	"github.com/porech/engarde/v2/internal/assets"
)

func webAssets() (http.Handler, error) { return http.FileServer(http.FS(assets.GetWebFS())), nil }
