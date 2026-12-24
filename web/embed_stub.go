//go:build !embedweb

package webassets

import "io/fs"

// DistFS reports that no SPA bundle was embedded into this build.
// Build with -tags embedweb after building web/dist to embed the frontend.
func DistFS() (fs.FS, bool) {
	return nil, false
}
