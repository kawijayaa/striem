package api

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
)

func TestStaticGzip(t *testing.T) {
	var packed bytes.Buffer
	zw := gzip.NewWriter(&packed)
	zw.Write([]byte("console.log(1)"))
	zw.Close()
	h := staticHandler(fstest.MapFS{
		"index.html":       {Data: []byte("<html>")},
		"assets/app.js.gz": {Data: packed.Bytes()},
	})
	get := func(path, accept string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		if accept != "" {
			r.Header.Set("Accept-Encoding", accept)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	w := get("/assets/app.js", "gzip, br")
	if w.Code != 200 || w.Header().Get("Content-Encoding") != "gzip" || !bytes.Equal(w.Body.Bytes(), packed.Bytes()) {
		t.Fatalf("gzip: %d %q", w.Code, w.Header())
	}
	if ct := w.Header().Get("Content-Type"); ct != "text/javascript; charset=utf-8" {
		t.Errorf("content type %q", ct)
	}
	if cc := w.Header().Get("Cache-Control"); cc != "public, max-age=31536000, immutable" {
		t.Errorf("cache %q", cc)
	}
	for _, accept := range []string{"", "identity", "gzip;q=0", "br, gzip; q=0.000"} {
		w = get("/assets/app.js", accept)
		body, _ := io.ReadAll(w.Body)
		if w.Code != 200 || w.Header().Get("Content-Encoding") != "" || string(body) != "console.log(1)" {
			t.Errorf("%q: %d %q %q", accept, w.Code, w.Header(), body)
		}
	}
	if w = get("/assets/app.js.gz", "gzip"); w.Code != 404 {
		t.Errorf("direct .gz: %d", w.Code)
	}
	if w = get("/", "gzip"); w.Code != 200 || w.Body.String() != "<html>" || w.Header().Get("Cache-Control") != "no-cache" {
		t.Errorf("index: %d %q", w.Code, w.Body.String())
	}
	for _, p := range []string{"/missing.js", "/assets/missing.js", "/assets/", "/assets"} {
		if w = get(p, "gzip"); w.Code != 404 || w.Header().Get("Cache-Control") != "no-cache" {
			t.Errorf("%s: %d %q", p, w.Code, w.Header().Get("Cache-Control"))
		}
	}
}

func TestAcceptsGzip(t *testing.T) {
	for header, want := range map[string]bool{
		"": false, "gzip": true, "GZIP": true, "deflate, gzip;q=1.0": true, "gzip;q=0": false,
		"*": true, "*;q=0": false, "br": false, "x-gzip": false, "gzip;q=0.5": true,
	} {
		if got := acceptsGzip(header); got != want {
			t.Errorf("%q: %v", header, got)
		}
	}
}
