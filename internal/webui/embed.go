// Package webui embeds the panel shell assets. Plugin UI files are served
// separately from their plugin packages.
package webui

import (
	"embed"
	"io/fs"
)

//go:embed static
var content embed.FS

// Static returns the embedded static filesystem rooted at "static".
func Static() fs.FS {
	sub, err := fs.Sub(content, "static")
	if err != nil {
		panic(err)
	}
	return sub
}
