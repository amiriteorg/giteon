package web

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"net/http"
	"path"

	"github.com/amiriteorg/giteon/assets"
)

//go:embed static
var static embed.FS

type file struct {
	content []byte
	kind    string
}

// files are what the pages need, by address. Each address has a part of its content's hash, so a browser can keep it.
var files, addresses = func() (map[string]file, map[string]string) {
	files, addresses := map[string]file{}, map[string]string{}
	kinds := map[string]string{
		".avif": "image/avif", ".css": "text/css; charset=utf-8", ".png": "image/png", ".js": "text/javascript; charset=utf-8", ".svg": "image/svg+xml", ".webp": "image/webp", ".woff2": "font/woff2",
	}
	add := func(from fs.FS, name string) {
		content, err := fs.ReadFile(from, name)
		if err != nil {
			panic(err) // it is part of the program
		}
		base := path.Base(name)
		if base == "style.css" { // names fonts, so it comes last
			for font, address := range addresses {
				content = bytes.ReplaceAll(content, []byte(`url("`+font+`")`), []byte(`url("`+address+`")`))
			}
		}
		hash := sha256.Sum256(content)
		address := "/static/" + hex.EncodeToString(hash[:6]) + "/" + base
		files[address], addresses[base] = file{content, kinds[path.Ext(name)]}, address
	}
	for _, name := range []string{"icon.svg", "fonts/inter.woff2", "fonts/inter-bold.woff2", "fonts/cormorant-garamond.woff2", "fonts/dm-mono.woff2"} {
		add(assets.Files, name)
	}
	for _, name := range []string{"static/giteon.js", "static/card.png", "static/lineage.avif", "static/lineage.webp", "static/lineage-phone.avif",
		"static/lineage-phone.webp", "static/review-dark.webp", "static/review-light.webp", "static/review-phone-dark.webp",
		"static/review-phone-light.webp", "static/style.css"} {
		add(static, name)
	}
	return files, addresses
}()

func serveFile(w http.ResponseWriter, r *http.Request) {
	f, found := files[r.URL.Path]
	if !found {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", f.kind)
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	_, _ = w.Write(f.content)
}
