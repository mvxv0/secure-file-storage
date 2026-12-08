package httputil

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func TestPropagateAndParseDeadlineHeader(t *testing.T) {
	expected := time.Now().UTC().Add(3 * time.Second).Truncate(time.Millisecond)
	ctx, cancel := context.WithDeadline(context.Background(), expected)
	defer cancel()

	req := httptest.NewRequest(http.MethodGet, "/internal/users/1/quota", nil)
	PropagateDeadline(ctx, req)

	parsed, ok := ParseDeadlineHeader(req)
	if !ok {
		t.Fatalf("ocekivano uspesno parsiranje %s zaglavlja", HeaderRequestDeadline)
	}
	if !parsed.Equal(expected) {
		t.Errorf("ocekivan rok %v, dobijen %v", expected, parsed)
	}
}

func TestResponseTimeoutMiddleware_AbortsAlreadyExpiredDeadline(t *testing.T) {
	var handlerCalls int32
	handler := ResponseTimeoutMiddleware(5*time.Second, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&handlerCalls, 1)
		WriteSuccess(w, http.StatusOK, "ne sme se izvrsiti", nil)
	}))

	req := httptest.NewRequest(http.MethodGet, "/api/folders", nil)
	expiredMs := time.Now().UTC().Add(-2 * time.Second).UnixMilli()
	req.Header.Set(HeaderRequestDeadline, strconv.FormatInt(expiredMs, 10))

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("ocekivan status 504 za vec istekao rok, dobijen %d", rec.Code)
	}
	if rec.Header().Get(HeaderProcessingAborted) != "true" {
		t.Errorf("ocekivan header %s: true", HeaderProcessingAborted)
	}
	if atomic.LoadInt32(&handlerCalls) != 0 {
		t.Errorf("handler ne sme biti pozvan kada je prosledjeni rok vec istekao (pozvan %d puta)", handlerCalls)
	}

	var resp APIResponse
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("neuspesno dekodiranje odgovora: %v", err)
	}
	if resp.Success {
		t.Errorf("ocekivano success=false za prekinut zahtev")
	}
}

func TestResponseTimeoutMiddleware_HonorsTighterIncomingDeadline(t *testing.T) {
	handler := ResponseTimeoutMiddleware(5*time.Second, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
			return
		case <-time.After(1 * time.Second):
			WriteSuccess(w, http.StatusOK, "kasni odgovor", nil)
		}
	}))

	req := httptest.NewRequest(http.MethodGet, "/api/files", nil)
	tightDeadline := time.Now().UTC().Add(80 * time.Millisecond).UnixMilli()
	req.Header.Set(HeaderRequestDeadline, strconv.FormatInt(tightDeadline, 10))

	start := time.Now()
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	elapsed := time.Since(start)

	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("ocekivan status 504 za kraci prosledjeni rok, dobijen %d", rec.Code)
	}
	if elapsed > 600*time.Millisecond {
		t.Errorf("middleware nije postovao kraci prosledjeni rok (trajalo %v umesto ~80ms)", elapsed)
	}
	if rec.Header().Get(HeaderProcessingAborted) != "true" {
		t.Errorf("ocekivan header %s: true", HeaderProcessingAborted)
	}
}

func TestCheckDeadline_AbortsWhenContextExpired(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	if err := CheckDeadline(ctx, "files-service", "before_quota_check"); err != nil {
		t.Fatalf("aktivan kontekst ne sme vratiti gresku, dobijeno: %v", err)
	}

	cancel()
	err := CheckDeadline(ctx, "files-service", "before_object_store_write")
	if !errors.Is(err, ErrProcessingAborted) {
		t.Fatalf("ocekivana greska ErrProcessingAborted nakon otkazivanja konteksta, dobijeno: %v", err)
	}
}
