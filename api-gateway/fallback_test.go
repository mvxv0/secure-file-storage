package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	commonhttp "github.com/mvxv0/secure-file-storage/common/httputil"
)

func TestHandleServiceFallback_Unavailable(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/notifications", nil)
	rec := httptest.NewRecorder()

	HandleServiceFallback(rec, req, "notifications-service", errors.New("dial tcp: connection refused"))

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("ocekivan status 503, dobijen %d", rec.Code)
	}
	if rec.Header().Get("X-Fallback-Applied") != "true" {
		t.Errorf("ocekivan header X-Fallback-Applied: true")
	}
	if rec.Header().Get("X-Unavailable-Service") != "notifications-service" {
		t.Errorf("ocekivan header X-Unavailable-Service: notifications-service")
	}

	var resp commonhttp.APIResponse
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("neuspesno dekodiranje odgovora: %v", err)
	}
	if resp.Success {
		t.Errorf("fallback odgovor ne sme lazno vratiti success=true")
	}
	if resp.Error == "" {
		t.Errorf("fallback odgovor mora sadrzati smislenu poruku o gresci")
	}
}

func TestHandleServiceFallback_Timeout(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/api/files", nil)
	rec := httptest.NewRecorder()

	HandleServiceFallback(rec, req, "files-service", context.DeadlineExceeded)

	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("ocekivan status 504 za timeout, dobijen %d", rec.Code)
	}
	if rec.Header().Get("X-Fallback-Applied") != "true" {
		t.Errorf("ocekivan header X-Fallback-Applied: true")
	}
}
