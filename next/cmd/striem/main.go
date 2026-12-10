// Command striem serves the v2 investigation workspace.
package main

import (
	"log"
	"net/http"
	"os"
)

func main() {
	addr := os.Getenv("STRIEM_ADDR")
	if addr == "" {
		addr = ":8080"
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	log.Fatal(http.ListenAndServe(addr, mux))
}
