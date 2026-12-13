// package web carries the built frontend inside the go binary, so the whole app
// is one file you can scp somewhere. `make web` fills web/dist, then go build embeds it.
package web

import (
	"embed"
	"io/fs"
)

// "all:" so the .gitkeep placeholder counts, otherwise a fresh clone
// wouldn't compile before the frontend is built
//
//go:embed all:dist
var dist embed.FS

// Dist returns the built frontend with "dist/" already stripped off.
func Dist() (fs.FS, error) {
	return fs.Sub(dist, "dist")
}
