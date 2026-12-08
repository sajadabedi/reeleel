package main

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestRunScanCommand(t *testing.T) {
	var gotAuth string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Errorf("decode request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"queued_count":10}`))
	}))
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	_, port, err := net.SplitHostPort(u.Host)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("LISTEN_ADDR", ":"+port)
	t.Setenv("SERVICE_API_TOKEN", "test-token")

	if code := runScanCommand([]string{"--all", "--limit", "10"}); code != 0 {
		t.Fatalf("expected exit 0, got %d", code)
	}
	if gotAuth != "Bearer test-token" {
		t.Fatalf("unexpected auth header %q", gotAuth)
	}
	if gotBody["mode"] != "all" || gotBody["limit"] != float64(10) {
		t.Fatalf("unexpected request body: %#v", gotBody)
	}
}

func TestRunScanCommandRejectsConflictingModes(t *testing.T) {
	if code := runScanCommand([]string{"--all", "--new"}); code != 2 {
		t.Fatalf("expected exit 2, got %d", code)
	}
}
