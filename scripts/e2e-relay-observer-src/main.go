package main

import (
	"io"
	"log"
	"net/http"
)

func main() {
	http.HandleFunc("/internal/iroh-relay/access", func(w http.ResponseWriter, r *http.Request) {
		req, err := http.NewRequestWithContext(r.Context(), r.Method, "http://127.0.0.1:24381/internal/iroh-relay/access", r.Body)
		if err != nil {
			http.Error(w, "request", http.StatusInternalServerError)
			return
		}
		req.Header = r.Header.Clone()
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			http.Error(w, "upstream", http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		log.Printf("endpoint=%s status=%d", r.Header.Get("X-Iroh-Nodeid"), resp.StatusCode)
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	})
	log.Fatal(http.ListenAndServe("127.0.0.1:24382", nil))
}
