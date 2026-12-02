package httputil

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestResponseTimeoutMiddleware_CompletesWithinTimeout(t *testing.T) {
	handler := ResponseTimeoutMiddleware(500*time.Millisecond, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		WriteSuccess(w, http.StatusOK, "brz odgovor", map[string]string{"status": "ok"})
	}))

	req := httptest.NewRequest(http.MethodGet, "/api/test", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("ocekivan status 200, dobijen %d", rec.Code)
	}
	if rec.Header().Get("X-Response-Timeout-Ms") != "500" {
		t.Errorf("ocekivan header X-Response-Timeout-Ms: 500, dobijen %q", rec.Header().Get("X-Response-Timeout-Ms"))
	}

	var resp APIResponse
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("neuspesno dekodiranje odgovora: %v", err)
	}
	if !resp.Success {
		t.Errorf("ocekivano success=true")
	}
}

func TestResponseTimeoutMiddleware_ExceedsTimeout(t *testing.T) {
	ctxCanceled := make(chan bool, 1)

	slowHandler := ResponseTimeoutMiddleware(60*time.Millisecond, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
			ctxCanceled <- true
			return
		case <-time.After(1 * time.Second):
			ctxCanceled <- false
			WriteSuccess(w, http.StatusOK, "kasni odgovor", nil)
		}
	}))

	req := httptest.NewRequest(http.MethodGet, "/api/slow", nil)
	rec := httptest.NewRecorder()
	slowHandler.ServeHTTP(rec, req)

	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("ocekivan status 504 Gateway Timeout, dobijen %d", rec.Code)
	}
	if rec.Header().Get("X-Response-Timeout-Exceeded") != "true" {
		t.Errorf("ocekivan header X-Response-Timeout-Exceeded: true")
	}

	var resp APIResponse
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("neuspesno dekodiranje odgovora: %v", err)
	}
	if resp.Success {
		t.Errorf("pri isteku timeout-a success mora biti false")
	}
	if resp.Error == "" {
		t.Errorf("pri isteku timeout-a mora postojati kontrolisana poruka o gresci")
	}

	select {
	case canceled := <-ctxCanceled:
		if !canceled {
			t.Errorf("ocekivano da se context zahteva otkaze nakon isteka timeout-a")
		}
	case <-time.After(300 * time.Millisecond):
		t.Errorf("handler nije primio otkazivanje konteksta na vreme")
	}
}

func TestLoadResponseTimeoutFromEnv(t *testing.T) {
	t.Setenv("RESPONSE_TIMEOUT_MS", "2500")
	if got := LoadResponseTimeout("NON_EXISTENT_KEY", 5000); got != 2500*time.Millisecond {
		t.Errorf("ocekivano 2500ms iz RESPONSE_TIMEOUT_MS, dobijeno %v", got)
	}

	t.Setenv("API_GATEWAY_RESPONSE_TIMEOUT_MS", "1200")
	if got := LoadResponseTimeout("API_GATEWAY_RESPONSE_TIMEOUT_MS", 5000); got != 1200*time.Millisecond {
		t.Errorf("ocekivano 1200ms iz API_GATEWAY_RESPONSE_TIMEOUT_MS, dobijeno %v", got)
	}
}
