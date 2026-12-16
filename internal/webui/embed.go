package webui

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var embeddedDist embed.FS

// DistFS returns the embedded frontend build directory (web/dist copied into
// internal/webui/dist at build time, or placeholder if building before frontend build).
func DistFS() (fs.FS, error) {
	return fs.Sub(embeddedDist, "dist")
}
