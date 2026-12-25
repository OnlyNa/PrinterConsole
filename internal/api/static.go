package api

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
)

type cachedStaticAsset struct {
	raw         []byte
	gz          []byte
	etag        string
	contentType string
	immutable   bool
}

type embeddedStaticServer struct {
	webFS fs.FS
	cache sync.Map // cleanPath -> *cachedStaticAsset
}

func newEmbeddedStaticServer(webFS fs.FS) *embeddedStaticServer {
	return &embeddedStaticServer{webFS: webFS}
}

func isCompressibleAsset(cleanPath, contentType string) bool {
	ext := strings.ToLower(path.Ext(cleanPath))
	switch ext {
	case ".js", ".mjs", ".css", ".html", ".svg", ".json", ".txt", ".xml", ".wasm":
		return true
	}
	lowerCT := strings.ToLower(contentType)
	return strings.HasPrefix(lowerCT, "text/") ||
		strings.Contains(lowerCT, "javascript") ||
		strings.Contains(lowerCT, "json") ||
		strings.Contains(lowerCT, "svg+xml")
}

func (e *embeddedStaticServer) loadAsset(cleanPath string) (*cachedStaticAsset, error) {
	if cached, ok := e.cache.Load(cleanPath); ok {
		return cached.(*cachedStaticAsset), nil
	}

	raw, err := fs.ReadFile(e.webFS, cleanPath)
	if err != nil {
		return nil, err
	}

	ct := mime.TypeByExtension(path.Ext(cleanPath))
	if ct == "" {
		ct = http.DetectContentType(raw)
	}
	sum := sha256.Sum256(raw)
	etag := `"` + hex.EncodeToString(sum[:12]) + `"`

	var gz []byte
	if len(raw) >= 1024 && isCompressibleAsset(cleanPath, ct) {
		var buf bytes.Buffer
		if gw, gzErr := gzip.NewWriterLevel(&buf, gzip.BestCompression); gzErr == nil {
			if _, wErr := gw.Write(raw); wErr == nil && gw.Close() == nil && buf.Len() < len(raw) {
				gz = buf.Bytes()
			}
		}
	}

	asset := &cachedStaticAsset{
		raw:         raw,
		gz:          gz,
		etag:        etag,
		contentType: ct,
		immutable:   strings.HasPrefix(cleanPath, "assets/"),
	}
	actual, _ := e.cache.LoadOrStore(cleanPath, asset)
	return actual.(*cachedStaticAsset), nil
}

func acceptsGzip(r *http.Request) bool {
	ae := r.Header.Get("Accept-Encoding")
	if ae == "" {
		return false
	}
	for _, part := range strings.Split(ae, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		enc, params, _ := strings.Cut(part, ";")
		if !strings.EqualFold(strings.TrimSpace(enc), "gzip") {
			continue
		}
		if strings.Contains(strings.ReplaceAll(strings.ToLower(params), " ", ""), "q=0") &&
			!strings.Contains(strings.ReplaceAll(strings.ToLower(params), " ", ""), "q=0.") {
			return false
		}
		return true
	}
	return false
}

func etagMatches(ifNoneMatch, etag string) bool {
	if ifNoneMatch == "" {
		return false
	}
	for _, part := range strings.Split(ifNoneMatch, ",") {
		tag := strings.TrimSpace(part)
		if tag == "*" || tag == etag || strings.TrimPrefix(tag, "W/") == etag {
			return true
		}
	}
	return false
}

func (e *embeddedStaticServer) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	clean := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if clean == "" || clean == "." {
		clean = "index.html"
	}

	asset, err := e.loadAsset(clean)
	if err != nil {
		// SPA fallback to index.html
		asset, err = e.loadAsset("index.html")
		if err != nil {
			http.Error(w, "frontend assets unavailable", http.StatusNotFound)
			return
		}
	}

	w.Header().Set("Content-Type", asset.contentType)
	w.Header().Set("ETag", asset.etag)
	if asset.immutable {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	if len(asset.gz) > 0 {
		w.Header().Add("Vary", "Accept-Encoding")
	}

	if etagMatches(r.Header.Get("If-None-Match"), asset.etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	payload := asset.raw
	if len(asset.gz) > 0 && acceptsGzip(r) {
		w.Header().Set("Content-Encoding", "gzip")
		payload = asset.gz
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(payload)
}
