// Package views embeds blkhole's HTML templates and static assets.
package views

import (
	"bytes"
	"embed"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
)

//go:embed templates/*.html templates/partials/*.html
var templateFS embed.FS

//go:embed static/*
var staticFS embed.FS

// Renderer compiles and renders embedded HTML pages and HTMX partials.
type Renderer struct {
	pages    map[string]*template.Template
	partials *template.Template
}

// NewRenderer parses all embedded page and partial templates at startup.
func NewRenderer() (*Renderer, error) {
	partials, err := template.ParseFS(templateFS, "templates/partials/*.html")
	if err != nil {
		return nil, fmt.Errorf("parse partial templates: %w", err)
	}

	pageNames := []string{
		"landing.html",
		"home.html",
		"login.html",
		"invite.html",
		"blocked.html",
		"qr_page.html",
		"oauth_authorize.html",
	}

	pages := make(map[string]*template.Template, len(pageNames))
	for _, name := range pageNames {
		clone, err := partials.Clone()
		if err != nil {
			return nil, fmt.Errorf("clone partials for %s: %w", name, err)
		}
		tmpl, err := clone.ParseFS(templateFS, "templates/base.html", "templates/"+name)
		if err != nil {
			return nil, fmt.Errorf("parse page template %s: %w", name, err)
		}
		pages[name] = tmpl
	}

	return &Renderer{
		pages:    pages,
		partials: partials,
	}, nil
}

// MustNewRenderer panics if any embedded HTML template fails to parse.
func MustNewRenderer() *Renderer {
	r, err := NewRenderer()
	if err != nil {
		panic(err)
	}
	return r
}

// RenderPage writes a full HTML page wrapped in base.html with the given HTTP status.
func (r *Renderer) RenderPage(w http.ResponseWriter, status int, name string, data any) {
	tmpl, ok := r.pages[name]
	if !ok {
		http.Error(w, "template not found", http.StatusInternalServerError)
		return
	}

	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, "base", data); err != nil {
		http.Error(w, "failed to render page", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

// RenderPartial writes a standalone HTML fragment for HTMX swaps.
func (r *Renderer) RenderPartial(w http.ResponseWriter, status int, name string, data any) {
	var buf bytes.Buffer
	if err := r.partials.ExecuteTemplate(&buf, name, data); err != nil {
		http.Error(w, "failed to render fragment", http.StatusInternalServerError)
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
