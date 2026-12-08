package httpclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/mvxv0/secure-file-storage/common/circuitbreaker"
	"github.com/mvxv0/secure-file-storage/common/env"
	"github.com/mvxv0/secure-file-storage/common/httputil"
)

const (
	DefaultRetryMaxAttempts       = 3
	DefaultRetryBaseDelayMs       = 200
	DefaultRetryMaxDelayMs        = 2000
	DefaultRetryBackoffMultiplier = 2
	maxAllowedRetryAttempts       = 10
)

// ErrRetryExhausted oznacava kontrolisanu gresku nakon sto su iscrpljeni svi dozvoljeni pokusaji ponovnog slanja zahteva.
var ErrRetryExhausted = errors.New("svi pokusaji ponovnog slanja zahteva su neuspesni")

// RetryConfig definise podesive parametre retry mehanizma (ogranicen broj pokusaja i pauza izmedju pokusaja).
type RetryConfig struct {
	MaxAttempts       int
	BaseDelay         time.Duration
	MaxDelay          time.Duration
	BackoffMultiplier int
}

// DefaultRetryConfig vraca podrazumevane bezbedne vrednosti za retry mehanizam.
func DefaultRetryConfig() RetryConfig {
	return RetryConfig{
		MaxAttempts:       DefaultRetryMaxAttempts,
		BaseDelay:         time.Duration(DefaultRetryBaseDelayMs) * time.Millisecond,
		MaxDelay:          time.Duration(DefaultRetryMaxDelayMs) * time.Millisecond,
		BackoffMultiplier: DefaultRetryBackoffMultiplier,
	}
}

// LoadRetryConfigFromEnv ucitava konfiguraciju retry mehanizma iz .env okruzenja.
func LoadRetryConfigFromEnv() RetryConfig {
	cfg := RetryConfig{
		MaxAttempts:       env.GetInt("HTTP_RETRY_MAX_ATTEMPTS", DefaultRetryMaxAttempts),
		BaseDelay:         time.Duration(env.GetInt("HTTP_RETRY_BASE_DELAY_MS", DefaultRetryBaseDelayMs)) * time.Millisecond,
		MaxDelay:          time.Duration(env.GetInt("HTTP_RETRY_MAX_DELAY_MS", DefaultRetryMaxDelayMs)) * time.Millisecond,
		BackoffMultiplier: env.GetInt("HTTP_RETRY_BACKOFF_MULTIPLIER", DefaultRetryBackoffMultiplier),
	}
	return cfg.Normalize()
}

// Normalize ogranicava broj pokusaja i postavlja bezbedne podrazumevane pauze izmedju pokusaja.
func (c RetryConfig) Normalize() RetryConfig {
	defaults := DefaultRetryConfig()
	if c.MaxAttempts < 1 {
		c.MaxAttempts = defaults.MaxAttempts
	}
	if c.MaxAttempts > maxAllowedRetryAttempts {
		c.MaxAttempts = maxAllowedRetryAttempts
	}
	if c.BaseDelay <= 0 {
		c.BaseDelay = defaults.BaseDelay
	}
	if c.MaxDelay <= 0 {
		c.MaxDelay = defaults.MaxDelay
	}
	if c.MaxDelay < c.BaseDelay {
		c.MaxDelay = c.BaseDelay
	}
	if c.BackoffMultiplier < 1 {
		c.BackoffMultiplier = defaults.BackoffMultiplier
	}
	return c
}

// DelayForAttempt racuna pauzu pre sledeceg pokusaja (eksponencijalni backoff ogranicen na MaxDelay).
func (c RetryConfig) DelayForAttempt(attempt int) time.Duration {
	norm := c.Normalize()
	if attempt <= 1 {
		return norm.BaseDelay
	}

	delay := norm.BaseDelay
	for i := 1; i < attempt; i++ {
		next := delay * time.Duration(norm.BackoffMultiplier)
		if next <= 0 || next >= norm.MaxDelay {
			return norm.MaxDelay
		}
		delay = next
	}
	return delay
}

// TotalTimeout racuna maksimalno zbirno vreme za sve pokusaje i pauze izmedju njih.
func TotalTimeout(perAttemptTimeout time.Duration, cfg RetryConfig) time.Duration {
	if perAttemptTimeout <= 0 {
		return 0
	}
	norm := cfg.Normalize()
	total := perAttemptTimeout * time.Duration(norm.MaxAttempts)
	for attempt := 1; attempt < norm.MaxAttempts; attempt++ {
		total += norm.DelayForAttempt(attempt)
	}
	return total
}

// IsIdempotentMethod proverava da li je HTTP metod bezbedan za ponavljanje bez rizika od dupliranja operacija.
// POST i PATCH se NE ponavljaju automatski kako se ne bi kreirali dupli fajlovi, folderi ili zahtevi.
func IsIdempotentMethod(method string) bool {
	switch strings.ToUpper(strings.TrimSpace(method)) {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodPut, http.MethodDelete:
		return true
	default:
		return false
	}
}

// CanRetryRequest proverava da li je konkretan HTTP zahtev bezbedno ponoviti (idempotentan metod i ponovljivo telo).
func CanRetryRequest(req *http.Request) bool {
	if req == nil || !IsIdempotentMethod(req.Method) {
		return false
	}
	if req.Body != nil && req.Body != http.NoBody && req.GetBody == nil {
		return false
	}
	return true
}

// IsRetryableStatusCode definise HTTP statuse za koje se aktivira retry (iskljucivo prolazne greske).
func IsRetryableStatusCode(statusCode int) bool {
	switch statusCode {
	case http.StatusRequestTimeout,
		http.StatusTooManyRequests,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

// IsRetryableError definise transportne greske za koje se aktivira retry (mrezni prekidi i timeout).
// Nikada ne ponavlja ako je klijent otkazao zahtev (context.Canceled) ili je Circuit Breaker otvoren.
func IsRetryableError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, circuitbreaker.ErrCircuitOpen) {
		return false
	}
	if IsTimeoutError(err) {
		return true
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr)
}

type cancelOnCloseReadCloser struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (c *cancelOnCloseReadCloser) Close() error {
	err := c.ReadCloser.Close()
	c.cancel()
	return err
}

// RetryTransport obavija http.RoundTripper i automatski ponavlja iskljucivo bezbedne (idempotentne) zahteve
// za unapred definisane prolazne greske uz ograniceni broj pokusaja i pauzu izmedju njih.
type RetryTransport struct {
	Base              http.RoundTripper
	Config            RetryConfig
	PerAttemptTimeout time.Duration
	ServiceName       string
}

// NewRetryTransport kreira novi RetryTransport sa normalizovanom konfiguracijom.
func NewRetryTransport(base http.RoundTripper, cfg RetryConfig, perAttemptTimeout time.Duration, serviceName string) *RetryTransport {
	if base == nil {
		base = http.DefaultTransport
	}
	return &RetryTransport{
		Base:              base,
		Config:            cfg.Normalize(),
		PerAttemptTimeout: perAttemptTimeout,
		ServiceName:       strings.TrimSpace(serviceName),
	}
}

func (t *RetryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	cfg := t.Config.Normalize()

	// Za ne-idempotentne zahteve (npr. POST/PATCH) ili kada telo nije ponovljivo, izvrsava se tacno jedan pokusaj
	if !CanRetryRequest(req) || cfg.MaxAttempts <= 1 {
		return t.executeSingleAttempt(req)
	}

	parentCtx := req.Context()
	var lastErr error

	for attempt := 1; attempt <= cfg.MaxAttempts; attempt++ {
		if err := parentCtx.Err(); err != nil {
			if lastErr != nil {
				return nil, fmt.Errorf("%w (%d/%d): %w", ErrRetryExhausted, attempt-1, cfg.MaxAttempts, lastErr)
			}
			return nil, err
		}

		attemptReq, err := cloneRequestForAttempt(req, attempt)
		if err != nil {
			return nil, err
		}

		resp, err := t.executeSingleAttempt(attemptReq)
		if err == nil {
			if !IsRetryableStatusCode(resp.StatusCode) || attempt == cfg.MaxAttempts {
				return resp, nil
			}

			lastErr = fmt.Errorf("prolazni HTTP status %d", resp.StatusCode)
			drainAndClose(resp.Body)
		} else {
			if !IsRetryableError(err) {
				return nil, err
			}
			lastErr = err
			if attempt == cfg.MaxAttempts {
				return nil, fmt.Errorf("%w (%d/%d): %w", ErrRetryExhausted, attempt, cfg.MaxAttempts, lastErr)
			}
		}

		delay := cfg.DelayForAttempt(attempt)
		target := t.ServiceName
		reqPath := ""
		if req.URL != nil {
			if target == "" {
				target = req.URL.Host
			}
			reqPath = req.URL.Path
		}
		log.Printf("[HTTP-RETRY] [%s] Pokusaj %d/%d za %s %s nije uspeo (%v). Ponovni pokusaj za %s...",
			target, attempt, cfg.MaxAttempts, req.Method, reqPath, lastErr, delay)

		if err := sleepWithContext(parentCtx, delay); err != nil {
			return nil, fmt.Errorf("%w (%d/%d): %w", ErrRetryExhausted, attempt, cfg.MaxAttempts, lastErr)
		}
	}

	return nil, fmt.Errorf("%w: %w", ErrRetryExhausted, lastErr)
}

func (t *RetryTransport) executeSingleAttempt(req *http.Request) (*http.Response, error) {
	if err := req.Context().Err(); err != nil {
		log.Printf("[UPSTREAM-ABORT] [%s] Odustajem od poziva %s: rok je vec istekao (%v)", t.ServiceName, req.URL.Path, err)
		return nil, err
	}

	if t.PerAttemptTimeout <= 0 {
		outReq := req.Clone(req.Context())
		httputil.PropagateDeadline(outReq.Context(), outReq)
		return t.Base.RoundTrip(outReq)
	}

	attemptCtx, cancel := context.WithTimeout(req.Context(), t.PerAttemptTimeout)
	outReq := req.Clone(attemptCtx)
	// Prosledjivanje preostalog roka obrade zavisnom servisu kroz X-Request-Deadline zaglavlje (zahtev 2.6.7 / US 07.06)
	httputil.PropagateDeadline(attemptCtx, outReq)

	resp, err := t.Base.RoundTrip(outReq)
	if err != nil {
		cancel()
		return nil, err
	}

	if resp.Body != nil {
		resp.Body = &cancelOnCloseReadCloser{
			ReadCloser: resp.Body,
			cancel:     cancel,
		}
	} else {
		cancel()
	}
	return resp, nil
}

func cloneRequestForAttempt(req *http.Request, attempt int) (*http.Request, error) {
	if attempt == 1 {
		return req, nil
	}

	cloned := req.Clone(req.Context())
	if req.GetBody != nil {
		body, err := req.GetBody()
		if err != nil {
			return nil, fmt.Errorf("neuspesno pripremanje tela zahteva za ponovni pokusaj: %w", err)
		}
		cloned.Body = body
	}
	return cloned, nil
}

func drainAndClose(body io.ReadCloser) {
	if body == nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(body, 64*1024))
	_ = body.Close()
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
