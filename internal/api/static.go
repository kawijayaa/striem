package api

import (
	"compress/gzip"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
)

// staticHandler serves the interface. Built scripts and styles are stored
// only gzipped; they go out as they are to clients that accept gzip and
// are decompressed for the rest.
func staticHandler(static fs.FS) http.Handler {
	files := http.FileServerFS(static)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if name == "" {
			name = "index.html"
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead || strings.HasSuffix(name, ".gz") {
			http.NotFound(w, r)
			return
		}
		// Only files are served: no directory listings, and only found
		// files are cached, so a missing asset is not cached for a year.
		info, err := fs.Stat(static, name)
		packed := err != nil
		if packed {
			info, err = fs.Stat(static, name+".gz")
		}
		if err != nil || !info.Mode().IsRegular() {
			w.Header().Set("Cache-Control", "no-cache")
			http.NotFound(w, r)
			return
		}
		if strings.HasPrefix(name, "assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		if packed {
			f, err := static.Open(name + ".gz")
			if err != nil {
				http.NotFound(w, r)
				return
			}
			defer f.Close()
			serveGzip(w, r, f, name)
			return
		}
		files.ServeHTTP(w, r)
	})
}

func serveGzip(w http.ResponseWriter, r *http.Request, f fs.File, name string) {
	header := w.Header()
	if t := mime.TypeByExtension(path.Ext(name)); t != "" {
		header.Set("Content-Type", t)
	}
	header.Add("Vary", "Accept-Encoding")
	if acceptsGzip(r.Header.Get("Accept-Encoding")) {
		header.Set("Content-Encoding", "gzip")
		if info, err := f.Stat(); err == nil {
			header.Set("Content-Length", strconv.FormatInt(info.Size(), 10))
		}
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			io.Copy(w, f)
		}
		return
	}
	zr, err := gzip.NewReader(f)
	if err != nil {
		http.Error(w, "unreadable asset", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		io.Copy(w, zr)
	}
}

// acceptsGzip reports whether an Accept-Encoding header allows gzip.
func acceptsGzip(header string) bool {
	for _, part := range strings.Split(header, ",") {
		coding, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		coding = strings.ToLower(strings.TrimSpace(coding))
		if coding != "gzip" && coding != "*" {
			continue
		}
		if q, ok := strings.CutPrefix(strings.ReplaceAll(strings.ToLower(params), " ", ""), "q="); ok {
			if v, err := strconv.ParseFloat(q, 64); err == nil && v == 0 {
				if coding == "gzip" {
					return false
				}
				continue
			}
		}
		return true
	}
	return false
}
