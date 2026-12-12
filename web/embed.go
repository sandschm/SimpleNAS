// Package web embeds the built Vue frontend (web/dist).
package web

import "embed"

// Dist holds the compiled frontend. Run `make web` to populate web/dist.
//
//go:embed all:dist
var Dist embed.FS
