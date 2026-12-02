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

// LoadResponseTimeout ucitava maksimalno vreme cekanja na odgovor iz konfiguracije (zahtev 2.6.6 / US 07.05).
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

// ResponseTimeoutMiddleware postavlja eksplicitan timeout za vracanje odgovora korisniku (zahtev 2.6.6 / US 07.05).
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

		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()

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
			dst.Set("X-Response-Timeout-Ms", timeoutMsStr)
			w.WriteHeader(tw.statusCode)
			_, _ = w.Write(tw.body.Bytes())

		case <-ctx.Done():
			tw.mu.Lock()
			tw.timedOut = true
			tw.mu.Unlock()

			// Ako je sam klijent prekinuo konekciju (context.Canceled), ne upisujemo 504 timeout
			if ctx.Err() == context.Canceled && r.Context().Err() == context.Canceled {
				return
			}

			log.Printf("[TIMEOUT] Isteklo maksimalno vreme cekanja (%s) za zahtev %s %s",
				timeout, r.Method, r.URL.Path)

			w.Header().Set("X-Response-Timeout-Ms", timeoutMsStr)
			w.Header().Set("X-Response-Timeout-Exceeded", "true")
			WriteError(
				w,
				http.StatusGatewayTimeout,
				fmt.Sprintf("Isteklo je maksimalno vreme cekanja na odgovor (%s). Zavisni servis nije odgovorio na vreme; pokusajte ponovo kasnije.", timeout),
			)
		}
	})
}
