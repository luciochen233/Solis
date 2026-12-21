package server

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"net/http"
	"strings"
	"sync"

	"Solis/internal/httpguard"
)

// Static files carry a content hash in their URL ({{asset "css/solis.css"}} →
// /static/css/solis.css?v=<10 hex>), so a changed file always gets a new URL
// and nobody has to remember to bump a version by hand. A request with the
// current hash may be cached for a year; anything else must be revalidated.
// Files referenced from inside lucio.css (fonts, ../brand/) cannot carry a
// hash: they are content-stable, renamed when they change.

var (
	assetOnce   sync.Once
	assetHashes map[string]string // path under static/ → hash
)

func loadAssetHashes() {
	assetOnce.Do(func() {
		assetHashes = map[string]string{}
		_ = fs.WalkDir(staticFS, "static", func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			data, err := staticFS.ReadFile(p)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(data)
			assetHashes[strings.TrimPrefix(p, "static/")] = hex.EncodeToString(sum[:])[:10]
			return nil
		})
	})
}

// assetURL is the template func "asset": the versioned URL of a static file.
// An unknown path is an error, which fails the render (and the test that
// renders every page), so a typo never ships as a broken link.
func assetURL(path string) (string, error) {
	loadAssetHashes()
	path = strings.TrimPrefix(path, "/")
	path = strings.TrimPrefix(path, "static/")
	h, ok := assetHashes[path]
	if !ok {
		return "", fmt.Errorf("asset %q: no such file under static/", path)
	}
	return "/static/" + path + "?v=" + h, nil
}

// staticHandler serves the embedded static files with cache headers: the
// immutable year for the current hash, no-cache (revalidate) otherwise.
func staticHandler() http.Handler {
	loadAssetHashes()
	sub, _ := fs.Sub(staticFS, "static")
	files := http.StripPrefix("/static/", http.FileServer(httpguard.NoDirFS{FS: http.FS(sub)}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/static/")
		if v := r.URL.Query().Get("v"); v != "" && v == assetHashes[path] {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		files.ServeHTTP(w, r)
	})
}
