package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"regexp"
)

var publicID = regexp.MustCompile(`^[a-f0-9-]{1,64}$`)
var endpointID = regexp.MustCompile(`^[a-f0-9]{64}$`)

func safeEndpoint(value string) string {
	if endpointID.MatchString(value) {
		return value
	}
	return "invalid"
}

func privateEndpoint(value string, port uint16) (netip.AddrPort, error) {
	addr, err := netip.ParseAddrPort(value)
	if err != nil || addr.Port() != port || !(addr.Addr().IsPrivate() || addr.Addr().IsLoopback()) {
		return netip.AddrPort{}, fmt.Errorf("invalid private endpoint")
	}
	return addr, nil
}

func observeGrant(resp *http.Response) error {
	if resp.Request.Method != http.MethodPost || resp.Request.URL.Path != "/access/relay-grants" || resp.StatusCode != http.StatusCreated {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 65537))
	if err != nil {
		return err
	}
	if len(body) > 65536 {
		return fmt.Errorf("relay grant response too large")
	}
	_ = resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(body))
	var grant struct {
		ID       string `json:"id"`
		Host     string `json:"host_id"`
		Endpoint string `json:"client_endpoint_id"`
	}
	if json.Unmarshal(body, &grant) == nil && publicID.MatchString(grant.ID) && publicID.MatchString(grant.Host) && endpointID.MatchString(grant.Endpoint) {
		log.Printf("grant=%s host=%s endpoint=%s", grant.ID, grant.Host, grant.Endpoint)
	}
	return nil
}

func main() {
	callbackBind := flag.String("callback-bind", "127.0.0.1:24382", "private callback listener")
	flag.Parse()
	if _, err := privateEndpoint(*callbackBind, 24382); err != nil {
		log.Fatal(err)
	}
	upstream, err := url.Parse("http://127.0.0.1:3000")
	if err != nil {
		log.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	proxy.ModifyResponse = observeGrant
	go func() { log.Fatal(http.ListenAndServe("127.0.0.1:24383", proxy)) }()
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
		log.Printf("endpoint=%s status=%d", safeEndpoint(r.Header.Get("X-Iroh-Nodeid")), resp.StatusCode)
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	})
	log.Fatal(http.ListenAndServe(*callbackBind, nil))
}
