package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRunScanCommand(t *testing.T) {
	var gotMethod, gotPath, gotAuth string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Errorf("decode request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"queued_count":10}`))
	}))
	defer srv.Close()

	t.Setenv("LISTEN_ADDR", srv.Listener.Addr().String())
	t.Setenv("SERVICE_API_TOKEN", "test-token")

	for _, args := range [][]string{{"--all", "--limit", "10"}, {"--all", "--limit=10"}} {
		gotBody = nil
		if code := runScanCommand(args); code != 0 {
			t.Fatalf("args %v: expected exit 0, got %d", args, code)
		}
		if gotMethod != http.MethodPost || gotPath != "/api/v1/scan" {
			t.Fatalf("args %v: unexpected request %s %s", args, gotMethod, gotPath)
		}
		if gotAuth != "Bearer test-token" {
			t.Fatalf("args %v: unexpected auth header %q", args, gotAuth)
		}
		if gotBody["mode"] != "all" || gotBody["limit"] != float64(10) {
			t.Fatalf("args %v: unexpected request body: %#v", args, gotBody)
		}
	}
}

func TestRunScanCommandRejectsConflictingModes(t *testing.T) {
	if code := runScanCommand([]string{"--all", "--new"}); code != 2 {
		t.Fatalf("expected exit 2, got %d", code)
	}
}

func TestRunScanCommandTrailerModeFlag(t *testing.T) {
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Errorf("decode request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"queued_count":2}`))
	}))
	defer srv.Close()

	t.Setenv("LISTEN_ADDR", srv.Listener.Addr().String())
	t.Setenv("SERVICE_API_TOKEN", "test-token")

	for _, tc := range []struct {
		args []string
		want string
	}{
		{args: []string{"--all", "--trailer-mode", "all"}, want: "all"},
		{args: []string{"--all", "--trailer-mode=BEST"}, want: "best"},
		{args: []string{"--all", "--trailer-mode=  BEST "}, want: "best"},
	} {
		gotBody = nil
		if code := runScanCommand(tc.args); code != 0 {
			t.Fatalf("args %v: expected exit 0, got %d", tc.args, code)
		}
		if gotBody["trailer_download_mode"] != tc.want {
			t.Fatalf("args %v: trailer_download_mode=%v, want %q", tc.args, gotBody["trailer_download_mode"], tc.want)
		}
	}

	for _, badArgs := range [][]string{
		{"--all", "--trailer-mode"},
		{"--all", "--trailer-mode=invalid"},
		{"--all", "--limit"},
		{"--all", "--limit=0"},
		{"--all", "--limit=-1"},
		{"--all", "--bogus"},
	} {
		if code := runScanCommand(badArgs); code != 2 {
			t.Fatalf("bad args %v: expected exit 2, got %d", badArgs, code)
		}
	}

	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"code":"invalid_query"}}`))
	}))
	defer errSrv.Close()
	t.Setenv("LISTEN_ADDR", errSrv.Listener.Addr().String())
	if code := runScanCommand([]string{"--all"}); code != 1 {
		t.Fatalf("expected exit 1 on HTTP 400 error response, got %d", code)
	}
}
