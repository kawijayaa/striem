package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHealthcheck(t *testing.T) {
	status := http.StatusOK
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ready" {
			t.Errorf("path %s", r.URL.Path)
		}
		w.WriteHeader(status)
	}))
	defer server.Close()
	_, port, _ := net.SplitHostPort(server.Listener.Addr().String())
	if code := healthcheck(":" + port); code != 0 {
		t.Errorf("ready: %d", code)
	}
	status = http.StatusServiceUnavailable
	if code := healthcheck("127.0.0.1:" + port); code != 1 {
		t.Errorf("loading: %d", code)
	}
	if code := healthcheck("nonsense"); code != 1 {
		t.Errorf("bad address: %d", code)
	}
}
