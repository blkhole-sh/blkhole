// Package views embeds blkhole's static assets and renders templ HTML views.
package views

import (
	"bytes"
	"embed"
	"io/fs"
	"net/http"

	"github.com/a-h/templ"
)

//go:embed static/*
var staticFS embed.FS

// Render writes a templ component as UTF-8 HTML with the given HTTP status.
func Render(w http.ResponseWriter, r *http.Request, status int, component templ.Component) {
	var buf bytes.Buffer
	if err := component.Render(r.Context(), &buf); err != nil {
		http.Error(w, "failed to render page", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

// StaticFS returns the embedded static/ asset filesystem.
func StaticFS() fs.FS {
	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		panic(err)
	}
	return sub
}
