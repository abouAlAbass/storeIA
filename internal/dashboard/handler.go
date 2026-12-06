package dashboard

import (
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"strings"

	"github.com/go-chi/chi/v5"
)

const (
	// MountPrefix is the canonical URL prefix where the embedded Dashboard SPA is served.
	MountPrefix = "/app"

	indexCacheControl = "no-store"
	assetCacheControl = "public, max-age=31536000, immutable"
)

// Handler serves the go:embed React Dashboard SPA with immutable caching for
// content-hashed assets and client-side routing fallback to index.html.
type Handler struct {
	fsys   fs.FS
	logger *slog.Logger
}

// NewHandler creates a Dashboard SPA HTTP handler backed by an embedded fs.FS.
func NewHandler(fsys fs.FS, logger *slog.Logger) *Handler {
	if logger == nil {
		logger = slog.Default()
	}
	return &Handler{
		fsys:   fsys,
		logger: logger,
	}
}

// Mount registers the SPA routes under /app (and redirects /dashboard -> /app/).
func (h *Handler) Mount(r chi.Router) {
	r.Get("/dashboard", redirectToApp)
	r.Get("/dashboard/*", redirectToApp)
	r.Get(MountPrefix, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, MountPrefix+"/", http.StatusMovedPermanently)
	})
	r.Get(MountPrefix+"/*", h.ServeHTTP)
	r.Head(MountPrefix+"/*", h.ServeHTTP)
}

func redirectToApp(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, MountPrefix+"/", http.StatusMovedPermanently)
}

// ServeHTTP serves static files from the embedded dist FS and falls back to
// index.html for client-side SPA routes.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.fsys == nil {
		http.Error(w, "dashboard unavailable", http.StatusServiceUnavailable)
		return
	}

	rel := strings.TrimPrefix(r.URL.Path, MountPrefix)
	rel = strings.TrimPrefix(rel, "/")
	cleaned := path.Clean("/" + rel)
	cleaned = strings.TrimPrefix(cleaned, "/")

	if cleaned == "" || cleaned == "." {
		h.serveIndex(w, r)
		return
	}

	if f, err := h.fsys.Open(cleaned); err == nil {
		defer f.Close()
		if stat, statErr := f.Stat(); statErr == nil && !stat.IsDir() {
			h.serveEmbeddedFile(w, r, cleaned, f, stat)
			return
		}
	}

	// Never serve index.html for missing hashed static assets.
	if strings.HasPrefix(cleaned, "assets/") || path.Ext(cleaned) != "" {
		http.NotFound(w, r)
		return
	}

	h.serveIndex(w, r)
}

func (h *Handler) serveIndex(w http.ResponseWriter, r *http.Request) {
	f, err := h.fsys.Open("index.html")
	if err != nil {
		h.logger.ErrorContext(r.Context(), "embedded dashboard index.html missing", slog.String("error", err.Error()))
		http.Error(w, "dashboard unavailable", http.StatusServiceUnavailable)
		return
	}
	defer f.Close()

	stat, err := f.Stat()
	if err != nil {
		http.Error(w, "dashboard unavailable", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", indexCacheControl)
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")

	if rs, ok := f.(io.ReadSeeker); ok {
		http.ServeContent(w, r, "index.html", stat.ModTime(), rs)
		return
	}

	data, readErr := io.ReadAll(f)
	if readErr != nil {
		http.Error(w, "failed to read dashboard index", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (h *Handler) serveEmbeddedFile(w http.ResponseWriter, r *http.Request, name string, f fs.File, stat fs.FileInfo) {
	if ext := path.Ext(name); ext != "" {
		if ct := mime.TypeByExtension(ext); ct != "" {
			w.Header().Set("Content-Type", ct)
		}
	}

	if strings.HasPrefix(name, "assets/") {
		w.Header().Set("Cache-Control", assetCacheControl)
	} else {
		w.Header().Set("Cache-Control", indexCacheControl)
	}
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")

	if rs, ok := f.(io.ReadSeeker); ok {
		http.ServeContent(w, r, path.Base(name), stat.ModTime(), rs)
		return
	}

	data, err := io.ReadAll(f)
	if err != nil {
		http.Error(w, "failed to read asset", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}
