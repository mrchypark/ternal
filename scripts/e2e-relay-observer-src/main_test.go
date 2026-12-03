package main

import (
	"bytes"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestObserveGrant(t *testing.T) {
	for _, tc := range []struct {
		endpoint string
		want     bool
	}{{strings.Repeat("a", 64), true}, {"invalid", false}} {
		body := `{"id":"a-1","host_id":"b-2","client_endpoint_id":"` + tc.endpoint + `","secret":"do-not-log"}`
		var logs bytes.Buffer
		old := log.Writer()
		log.SetOutput(&logs)
		resp := &http.Response{StatusCode: http.StatusCreated, Body: io.NopCloser(strings.NewReader(body)), Request: &http.Request{Method: http.MethodPost, URL: &url.URL{Path: "/access/relay-grants"}}}
		err := observeGrant(resp)
		log.SetOutput(old)
		got, readErr := io.ReadAll(resp.Body)
		if err != nil || readErr != nil || string(got) != body {
			t.Fatalf("response changed: %q %v %v", got, err, readErr)
		}
		if strings.Contains(logs.String(), "do-not-log") || strings.Contains(logs.String(), "grant=a-1") != tc.want {
			t.Fatalf("unexpected log: %q", logs.String())
		}
	}
}

func TestPrivateEndpoint(t *testing.T) {
	for _, tc := range []struct {
		address string
		valid   bool
	}{
		{"127.0.0.1:24382", true}, {"10.1.2.3:24382", true}, {"[fd00::1]:24382", true},
		{"0.0.0.0:24382", false}, {"8.8.8.8:24382", false}, {"example.com:24382", false}, {"10.1.2.3:1", false},
	} {
		_, err := privateEndpoint(tc.address, 24382)
		if (err == nil) != tc.valid {
			t.Errorf("privateEndpoint(%q) error=%v", tc.address, err)
		}
	}
}

func TestSafeEndpoint(t *testing.T) {
	valid := strings.Repeat("a", 64)
	if safeEndpoint(valid) != valid || safeEndpoint("token\nforged") != "invalid" || safeEndpoint(strings.Repeat("F", 64)) != "invalid" {
		t.Fatal("callback endpoint log was not sanitized")
	}
}
