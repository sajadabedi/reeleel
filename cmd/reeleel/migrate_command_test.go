package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestRunMigrateCommand(t *testing.T) {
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
		_, _ = w.Write([]byte(`{"moved_count":1}`))
	}))
	defer srv.Close()

	t.Setenv("LISTEN_ADDR", srv.Listener.Addr().String())
	t.Setenv("SERVICE_API_TOKEN", "migrate-cli-token")

	// Dry-run with limit and repeatable --item-id.
	if code := runMigrateCommand([]string{"--dry-run", "--limit", "5", "--item-id", "item-1", "--item-id=item-2"}); code != 0 {
		t.Fatalf("dry-run expected exit 0, got %d", code)
	}
	if gotMethod != http.MethodPost || gotPath != "/api/v1/trailers/migrate" || gotAuth != "Bearer migrate-cli-token" {
		t.Fatalf("unexpected request %s %s auth=%q", gotMethod, gotPath, gotAuth)
	}
	if gotBody["dry_run"] != true || gotBody["limit"] != float64(5) {
		t.Fatalf("unexpected dry-run body: %#v", gotBody)
	}
	if !reflect.DeepEqual(gotBody["item_ids"], []any{"item-1", "item-2"}) {
		t.Fatalf("unexpected item_ids: %#v", gotBody["item_ids"])
	}

	// Apply with --limit=.
	gotBody = nil
	if code := runMigrateCommand([]string{"--apply", "--limit=2"}); code != 0 {
		t.Fatalf("apply expected exit 0, got %d", code)
	}
	if gotBody["dry_run"] != false || gotBody["limit"] != float64(2) {
		t.Fatalf("unexpected apply body: %#v", gotBody)
	}
}

func TestRunMigrateCommandValidationAndErrors(t *testing.T) {
	for _, badArgs := range [][]string{
		nil,
		{},
		{"--dry-run", "--apply"},
		{"--dry-run", "--limit"},
		{"--dry-run", "--limit=0"},
		{"--dry-run", "--limit=-3"},
		{"--apply", "--item-id"},
		{"--apply", "--item-id=   "},
		{"--apply", "--unknown"},
	} {
		if code := runMigrateCommand(badArgs); code != 2 {
			t.Fatalf("bad args %v: expected exit 2, got %d", badArgs, code)
		}
	}

	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"code":"invalid_query"}}`))
	}))
	defer errSrv.Close()
	t.Setenv("LISTEN_ADDR", errSrv.Listener.Addr().String())
	if code := runMigrateCommand([]string{"--dry-run"}); code != 1 {
		t.Fatalf("expected exit 1 on HTTP 400 response, got %d", code)
	}
}
