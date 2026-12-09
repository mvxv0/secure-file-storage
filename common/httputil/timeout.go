package httputil

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/mvxv0/secure-file-storage/common/env"
)

const DefaultResponseTimeoutMs = 10000 // 10 sekundi podrazumevani timeout za odgovor korisniku

// LoadResponseTimeout ucitava maksimalno vreme cekanja na odgovor iz konfiguracije
// Prvo proverava promenljivu specificnu za servis (npr. API_GATEWAY_RESPONSE_TIMEOUT_MS),
// zatim globalnu RESPONSE_TIMEOUT_MS, i na kraju podrazumevanu vrednost u milisekundama.
func LoadResponseTimeout(serviceEnvKey string, defaultMs int) time.Duration {
	if defaultMs <= 0 {
		defaultMs = DefaultResponseTimeoutMs
	}
	if serviceEnvKey != "" {
		if ms := env.GetInt(serviceEnvKey, 0); ms > 0 {
			return time.Duration(ms) * time.Millisecond
		}
	}
	ms := env.GetInt("RESPONSE_TIMEOUT_MS", defaultMs)
	if ms <= 0 {
		ms = defaultMs
	}
	return time.Duration(ms) * time.Millisecond
}

type timeoutResponseWriter struct {
	mu          sync.Mutex
	header      http.Header
	body        bytes.Buffer
	statusCode  int
	wroteHeader bool
	timedOut    bool
}

func newTimeoutResponseWriter() *timeoutResponseWriter {
	return &timeoutResponseWriter{
		header:     make(http.Header),
		statusCode: http.StatusOK,
	}
}

func (tw *timeoutResponseWriter) Header() http.Header {
	return tw.header
}

func (tw *timeoutResponseWriter) WriteHeader(code int) {
	tw.mu.Lock()
	defer tw.mu.Unlock()
	if tw.timedOut || tw.wroteHeader {
		return
	}
	tw.statusCode = code
	tw.wroteHeader = true
}

func (tw *timeoutResponseWriter) Write(b []byte) (int, error) {
	tw.mu.Lock()
	defer tw.mu.Unlock()
	if tw.timedOut {
		return 0, http.ErrHandlerTimeout
	}
	if !tw.wroteHeader {
		tw.statusCode = http.StatusOK
		tw.wroteHeader = true
	}
	return tw.body.Write(b)
}

// ResponseTimeoutMiddleware postavlja eksplicitan timeout za vracanje odgovora korisniku
// Prosledjuje context.WithTimeout narednom handleru kako zavisni servisi i baze ne bi cekali neograniceno dugo,
// a pri isteku roka vraca kontrolisan 504 Gateway Timeout JSON odgovor o gresci.
func ResponseTimeoutMiddleware(timeout time.Duration, next http.Handler) http.Handler {
	if timeout <= 0 {
		return next
	}

	timeoutMsStr := strconv.FormatInt(timeout.Milliseconds(), 10)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodOptions {
			next.ServeHTTP(w, r)
			return
		}

		// Provera prosledjenog roka obrade iz X-Request-Deadline zaglavlja (zahtev 2.6.7 / US 07.06)
		now := time.Now().UTC()
		deadline, alreadyExpired, fromHeader := EffectiveDeadline(r, timeout, now)
		if alreadyExpired {
			log.Printf("[UPSTREAM-ABORT] Zahtev %s %s je odbijen pre pocetka obrade: prosledjeni rok (%s) je vec istekao",
				r.Method, r.URL.Path, deadline.Format(time.RFC3339))
			w.Header().Set("X-Response-Timeout-Ms", timeoutMsStr)
			w.Header().Set("X-Response-Timeout-Exceeded", "true")
			w.Header().Set(HeaderProcessingAborted, "true")
			WriteError(
				w,
				http.StatusGatewayTimeout,
				"Obrada zahteva je prekinuta pre pocetka jer je prosledjeni rok za odgovor vec istekao.",
			)
			return
		}

		var (
			ctx    context.Context
			cancel context.CancelFunc
		)
		if fromHeader {
			ctx, cancel = context.WithDeadline(r.Context(), deadline)
		} else {
			ctx, cancel = context.WithTimeout(r.Context(), timeout)
		}
		defer cancel()

		effectiveRemaining := time.Until(deadline).Round(time.Millisecond)
		effectiveMsStr := timeoutMsStr
		if fromHeader && effectiveRemaining > 0 {
			effectiveMsStr = strconv.FormatInt(effectiveRemaining.Milliseconds(), 10)
		}

		tw := newTimeoutResponseWriter()
		done := make(chan struct{})
		panicChan := make(chan interface{}, 1)

		go func() {
			defer func() {
				if p := recover(); p != nil {
					panicChan <- p
				}
				close(done)
			}()
			next.ServeHTTP(tw, r.WithContext(ctx))
		}()

		select {
		case p := <-panicChan:
			panic(p)

		case <-done:
			tw.mu.Lock()
			defer tw.mu.Unlock()
			if tw.timedOut {
				return
			}
			dst := w.Header()
			for k, vals := range tw.header {
				for _, v := range vals {
					dst.Add(k, v)
				}
			}
			dst.Set("X-Response-Timeout-Ms", effectiveMsStr)
			w.WriteHeader(tw.statusCode)
			_, _ = w.Write(tw.body.Bytes())

		case <-ctx.Done():
			tw.mu.Lock()
			tw.timedOut = true
			tw.mu.Unlock()

			// Ako je sam klijent ili gateway prekinuo konekciju (context.Canceled), evidentiramo prekid obrade
			if ctx.Err() == context.Canceled && r.Context().Err() == context.Canceled {
				log.Printf("[UPSTREAM-ABORT] Obrada zahteva %s %s je prekinuta jer je pozivalac otkazao zahtev",
					r.Method, r.URL.Path)
				return
			}

			log.Printf("[UPSTREAM-ABORT] Isteklo maksimalno vreme cekanja (fromHeader=%v, rok=%s) za zahtev %s %s — prekid obrade",
				fromHeader, deadline.Format(time.RFC3339), r.Method, r.URL.Path)

			w.Header().Set("X-Response-Timeout-Ms", effectiveMsStr)
			w.Header().Set("X-Response-Timeout-Exceeded", "true")
			w.Header().Set(HeaderProcessingAborted, "true")
			WriteError(
				w,
				http.StatusGatewayTimeout,
				fmt.Sprintf("Isteklo je maksimalno vreme cekanja na odgovor (%s). Obrada zahteva je prekinuta; pokusajte ponovo kasnije.", timeout),
			)
		}
	})
}
