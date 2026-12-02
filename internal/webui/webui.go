package webui

import (
	"embed"
	"io/fs"
	"net/http"
	"strings"
)

//go:embed static/*
var staticFiles embed.FS

// NewHandler returns an http.Handler serving the embedded WebUI under basePath (e.g., "/ui").
func NewHandler(basePath string) http.Handler {
	sub, err := fs.Sub(staticFiles, "static")
	if err != nil {
		panic(err)
	}
	fileServer := http.FileServer(http.FS(sub))

	prefix := strings.TrimRight(basePath, "/")
	if prefix == "" {
		prefix = "/ui"
	}
	stripped := http.StripPrefix(prefix+"/", fileServer)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == prefix {
			http.Redirect(w, r, prefix+"/", http.StatusFound)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		stripped.ServeHTTP(w, r)
	})
}

// ServeLoginPage writes the standalone self-contained API key login gate page.
func ServeLoginPage(w http.ResponseWriter) {
	data, err := staticFiles.ReadFile("static/login.html")
	if err != nil {
		http.Error(w, "login page unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}
