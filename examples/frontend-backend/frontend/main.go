// Frontend for the frontend-backend e2e example: serves an embedded
// index page, answers /healthz for the readiness probe, and exposes
// /frontend-info, which fetches the backend through BACKEND_URL
// (cluster-internal DNS) to prove the env wiring end to end.
package main

import (
	_ "embed"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"time"
)

//go:embed index.html
var indexHTML string

func main() {
	backendURL := os.Getenv("BACKEND_URL")
	if backendURL == "" {
		backendURL = "http://backend:8080"
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "ok")
	})
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, indexHTML)
	})
	mux.HandleFunc("GET /frontend-info", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		client := &http.Client{Timeout: 5 * time.Second}
		resp, err := client.Get(backendURL + "/api/hello")
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			fmt.Fprintf(w, `{"error":"backend fetch failed: %v"}`, err)
			return
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			fmt.Fprintf(w, `{"error":"backend read failed: %v"}`, err)
			return
		}
		fmt.Fprintf(w, `{"backendUrl":%q,"backendStatus":%d,"backend":%s}`,
			backendURL, resp.StatusCode, body)
	})

	addr := ":8080"
	log.Printf("frontend listening on %s (BACKEND_URL=%s)", addr, backendURL)
	log.Fatal(http.ListenAndServe(addr, mux))
}
