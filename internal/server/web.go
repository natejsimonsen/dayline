package server

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"net/http"
	"strings"

	"github.com/natejsimonsen/dayline/web"
)

// serveWeb adds the interface: everything in web/.
func serveWeb(mux *http.ServeMux) {
	static := http.FileServerFS(web.Files)

	// The service worker carries a fingerprint of web/, so a deploy updates the
	// installed app.
	worker, err := fs.ReadFile(web.Files, "sw.js")
	if err != nil {
		panic(err)
	}
	worker = bytes.ReplaceAll(worker, []byte("__VERSION__"), []byte(fingerprint(web.Files)))
	mux.HandleFunc("GET /sw.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		w.Header().Set("Cache-Control", "no-cache")
		w.Write(worker)
	})

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".go") { // the embed declaration isn't part of the interface
			http.NotFound(w, r)
			return
		}
		cache := "no-cache"
		if strings.HasPrefix(r.URL.Path, "/fonts/") {
			cache = "public, max-age=31536000, immutable"
		}
		w.Header().Set("Cache-Control", cache)
		static.ServeHTTP(w, r)
	})
}

func fingerprint(files fs.FS) string {
	hash := sha256.New()
	fs.WalkDir(files, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(files, path)
		fmt.Fprintln(hash, path)
		hash.Write(data)
		return err
	})
	return fmt.Sprintf("%x", hash.Sum(nil))[:12]
}
