package dashboardassets

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var rawDistFS embed.FS

// DistFS returns the embedded production build of the React Dashboard SPA
// rooted at web/dashboard/dist.
func DistFS() (fs.FS, error) {
	return fs.Sub(rawDistFS, "dist")
}
