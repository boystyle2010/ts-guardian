package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHealthHandler(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()

	healthHandler(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("kỳ vọng status 200, nhận được %d", rec.Code)
	}
	if rec.Body.String() != "ok" {
		t.Fatalf("kỳ vọng body 'ok', nhận được %q", rec.Body.String())
	}
}
