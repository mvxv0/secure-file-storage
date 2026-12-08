package httpclient

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"time"

	"github.com/mvxv0/secure-file-storage/common/env"
	"github.com/mvxv0/secure-file-storage/common/tlsutil"
)

const (
	DefaultTimeoutSeconds               = 5
	DefaultDialTimeoutSeconds           = 3
	DefaultTLSHandshakeTimeoutSeconds   = 5
	DefaultResponseHeaderTimeoutSeconds = 5
	DefaultIdleConnTimeoutSeconds       = 60
	DefaultMaxIdleConns                 = 100
	DefaultMaxIdleConnsPerHost          = 20
	DefaultMaxConnsPerHost              = 0
)

// ErrRequestTimeout oznacava kontrolisanu gresku kada istekne vreme cekanja na odgovor drugog servisa
var ErrRequestTimeout = errors.New("isteklo je vreme cekanja na odgovor servisa")

// Config definise centralnu konfiguraciju za HTTP klijente, timeout i retry izmedju mikroservisa.
type Config struct {
	Timeout               time.Duration
	DialTimeout           time.Duration
	TLSHandshakeTimeout   time.Duration
	ResponseHeaderTimeout time.Duration
	IdleConnTimeout       time.Duration
	MaxIdleConns          int
	MaxIdleConnsPerHost   int
	MaxConnsPerHost       int
	CACertFile            string
	Retry                 RetryConfig
}

// DefaultConfig vraca podrazumevane bezbedne vrednosti timeout-a, connection pool-a i retry mehanizma.
func DefaultConfig() Config {
	return Config{
		Timeout:               time.Duration(DefaultTimeoutSeconds) * time.Second,
		DialTimeout:           time.Duration(DefaultDialTimeoutSeconds) * time.Second,
		TLSHandshakeTimeout:   time.Duration(DefaultTLSHandshakeTimeoutSeconds) * time.Second,
		ResponseHeaderTimeout: time.Duration(DefaultResponseHeaderTimeoutSeconds) * time.Second,
		IdleConnTimeout:       time.Duration(DefaultIdleConnTimeoutSeconds) * time.Second,
		MaxIdleConns:          DefaultMaxIdleConns,
		MaxIdleConnsPerHost:   DefaultMaxIdleConnsPerHost,
		MaxConnsPerHost:       DefaultMaxConnsPerHost,
		Retry:                 DefaultRetryConfig(),
	}
}

// LoadConfigFromEnv ucitava centralnu konfiguraciju HTTP klijenta iz okruzenja (.env).
func LoadConfigFromEnv() Config {
	cfg := Config{
		Timeout:               time.Duration(env.GetInt("HTTP_CLIENT_TIMEOUT_SECONDS", DefaultTimeoutSeconds)) * time.Second,
		DialTimeout:           time.Duration(env.GetInt("HTTP_CLIENT_DIAL_TIMEOUT_SECONDS", DefaultDialTimeoutSeconds)) * time.Second,
		TLSHandshakeTimeout:   time.Duration(env.GetInt("HTTP_CLIENT_TLS_HANDSHAKE_TIMEOUT_SECONDS", DefaultTLSHandshakeTimeoutSeconds)) * time.Second,
		ResponseHeaderTimeout: time.Duration(env.GetInt("HTTP_CLIENT_RESPONSE_HEADER_TIMEOUT_SECONDS", DefaultResponseHeaderTimeoutSeconds)) * time.Second,
		IdleConnTimeout:       time.Duration(env.GetInt("HTTP_CLIENT_IDLE_CONN_TIMEOUT_SECONDS", DefaultIdleConnTimeoutSeconds)) * time.Second,
		MaxIdleConns:          env.GetInt("HTTP_CLIENT_MAX_IDLE_CONNS", DefaultMaxIdleConns),
		MaxIdleConnsPerHost:   env.GetInt("HTTP_CLIENT_MAX_IDLE_CONNS_PER_HOST", DefaultMaxIdleConnsPerHost),
		MaxConnsPerHost:       env.GetInt("HTTP_CLIENT_MAX_CONNS_PER_HOST", DefaultMaxConnsPerHost),
		CACertFile:            env.GetString("TLS_CA_CERT_FILE", ""),
		Retry:                 LoadRetryConfigFromEnv(),
	}
	return cfg.Normalize()
}

// Normalize popunjava nevalidne ili nulte vrednosti podrazumevanim bezbednim vrednostima.
func (c Config) Normalize() Config {
	defaults := DefaultConfig()
	if c.Timeout <= 0 {
		c.Timeout = defaults.Timeout
	}
	if c.DialTimeout <= 0 {
		c.DialTimeout = defaults.DialTimeout
	}
	if c.TLSHandshakeTimeout <= 0 {
		c.TLSHandshakeTimeout = defaults.TLSHandshakeTimeout
	}
	if c.ResponseHeaderTimeout <= 0 {
		c.ResponseHeaderTimeout = defaults.ResponseHeaderTimeout
	}
	if c.IdleConnTimeout <= 0 {
		c.IdleConnTimeout = defaults.IdleConnTimeout
	}
	if c.MaxIdleConns <= 0 {
		c.MaxIdleConns = defaults.MaxIdleConns
	}
	if c.MaxIdleConnsPerHost <= 0 {
		c.MaxIdleConnsPerHost = defaults.MaxIdleConnsPerHost
	}
	if c.MaxConnsPerHost < 0 {
		c.MaxConnsPerHost = defaults.MaxConnsPerHost
	}
	c.Retry = c.Retry.Normalize()
	return c
}

// NewTransport kreira centralno konfigurisan http.Transport za konekcioni pool i timeout-ove.
func NewTransport(cfg Config) *http.Transport {
	c := cfg.Normalize()
	dialer := &net.Dialer{
		Timeout:   c.DialTimeout,
		KeepAlive: 30 * time.Second,
	}

	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          c.MaxIdleConns,
		MaxIdleConnsPerHost:   c.MaxIdleConnsPerHost,
		MaxConnsPerHost:       c.MaxConnsPerHost,
		IdleConnTimeout:       c.IdleConnTimeout,
		TLSHandshakeTimeout:   c.TLSHandshakeTimeout,
		ResponseHeaderTimeout: c.ResponseHeaderTimeout,
		ExpectContinueTimeout: 1 * time.Second,
	}

	if c.CACertFile != "" {
		tlsCfg, err := tlsutil.LoadClientTLSConfig(c.CACertFile)
		if err != nil {
			log.Printf("[HTTP-CLIENT] Upozorenje: neuspesno ucitavanje internog CA sertifikata '%s': %v", c.CACertFile, err)
		} else if tlsCfg != nil {
			transport.TLSClientConfig = tlsCfg
		}
	}

	return transport
}

// NewClient kreira centralno konfigurisan http.Client sa zadatim timeout-om i transportom.
func NewClient(cfg Config) *http.Client {
	c := cfg.Normalize()
	return &http.Client{
		Timeout:   c.Timeout,
		Transport: NewTransport(c),
	}
}

// NewClientWithRetry kreira centralno konfigurisan http.Client sa ugradjenim retry mehanizmom za idempotentne zahteve.
func NewClientWithRetry(cfg Config, serviceName string) *http.Client {
	c := cfg.Normalize()
	retryTransport := NewRetryTransport(NewTransport(c), c.Retry, c.Timeout, serviceName)
	return &http.Client{
		Timeout:   TotalTimeout(c.Timeout, c.Retry),
		Transport: retryTransport,
	}
}

// IsTimeoutError proverava da li je greska nastala zbog isteka vremena (timeout / deadline exceeded).
func IsTimeoutError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrRequestTimeout) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

// WrapTimeoutError pretvara gresku isteka vremena u kontrolisanu gresku sa nazivom ciljanog servisa.
func WrapTimeoutError(serviceName string, err error) error {
	if IsTimeoutError(err) {
		return fmt.Errorf("%w (%s): %v", ErrRequestTimeout, serviceName, err)
	}
	return err
}
