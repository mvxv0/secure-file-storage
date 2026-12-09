package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/mvxv0/secure-file-storage/common/circuitbreaker"
	"github.com/mvxv0/secure-file-storage/common/env"
	"github.com/mvxv0/secure-file-storage/common/httpclient"
	commonhttp "github.com/mvxv0/secure-file-storage/common/httputil"
)

// circuitBreakerTransport obavija HTTP transport i stiti pozive ka mikroservisu Circuit Breaker obrascem
type circuitBreakerTransport struct {
	base http.RoundTripper
	cb   *circuitbreaker.CircuitBreaker
}

func (t *circuitBreakerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.cb != nil && !t.cb.Allow() {
		return nil, circuitbreaker.ErrCircuitOpen
	}

	resp, err := t.base.RoundTrip(req)
	if err != nil {
		if t.cb != nil && !errors.Is(err, context.Canceled) {
			t.cb.RecordFailure()
		}
		return nil, err
	}

	if t.cb != nil {
		if resp.StatusCode >= http.StatusInternalServerError {
			t.cb.RecordFailure()
		} else {
			t.cb.RecordSuccess()
		}
	}
	return resp, nil
}

// kreira reverse proxy koji prosledjuje zahteve sa api-gateway-a na odgovarajuci mikroservis
// uz centralno konfigurisan HTTP transport, Retry mehanizam za idempotentne zahteve, Circuit Breaker zastitu i fallback
func newServiceProxy(targetURL string, serviceName string, transport http.RoundTripper, httpCfg httpclient.Config, cb *circuitbreaker.CircuitBreaker) http.Handler {
	parsedURL, err := url.Parse(targetURL)
	if err != nil {
		log.Fatalf("Nevalidan URL za %s (%s): %v", serviceName, targetURL, err)
	}

	proxy := httputil.NewSingleHostReverseProxy(parsedURL)
	baseTransport := transport
	if baseTransport == nil {
		baseTransport = http.DefaultTransport
	}
	retryTransport := httpclient.NewRetryTransport(baseTransport, httpCfg.Retry, httpCfg.Timeout, serviceName)
	proxy.Transport = &circuitBreakerTransport{
		base: retryTransport,
		cb:   cb,
	}
	// fallback logika kada zavisni mikroservis nije dostupan, ne odgovori u roku ili je Circuit Breaker otvoren
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		HandleServiceFallback(w, r, serviceName, err)
	}

	overallTimeout := httpclient.TotalTimeout(httpCfg.Timeout, httpCfg.Retry)
	if overallTimeout <= 0 {
		return proxy
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), overallTimeout)
		defer cancel()

		outReq := r.WithContext(ctx)
		// Prosledjivanje krajnjeg roka obrade zavisnom servisu (zahtev 2.6.7 / US 07.06)
		commonhttp.PropagateDeadline(ctx, outReq)
		proxy.ServeHTTP(w, outReq)
	})
}

func main() {
	// ucitava promenljive iz .env fajla
	env.Load()

	// api-gateway slusa na portu 8080 (glavna ulazna tacka za klijenta / postman)
	port := env.GetString("API_GATEWAY_PORT", "8080")
	frontendURL := env.GetString("FRONTEND_URL", "https://localhost:4200")
	jwtSecret := env.GetString("JWT_SECRET", "dev-secret-key-promeni-u-produkciji")

	// HTTPS / TLS konfiguracija izmedju klijentske aplikacije i API Gateway-a
	tlsEnabled := strings.ToLower(env.GetString("TLS_ENABLED", "true")) != "false"
	tlsCertFile := env.GetString("TLS_CERT_FILE", "certs/gateway.crt")
	tlsKeyFile := env.GetString("TLS_KEY_FILE", "certs/gateway.key")

	// parametri za DoS zastitu / rate limiting
	rateLimitMax := env.GetInt("RATE_LIMIT_MAX_REQUESTS", 60)
	rateLimitAuthMax := env.GetInt("RATE_LIMIT_AUTH_MAX_REQUESTS", 20)
	rateLimitWindow := time.Duration(env.GetInt("RATE_LIMIT_WINDOW_SECONDS", 60)) * time.Second
	rateLimiter := NewRateLimiter(rateLimitMax, rateLimitAuthMax, rateLimitWindow, jwtSecret)

	// adrese i portovi mikroservisa na koje gateway prosledjuje zahteve (interna komunikacija je HTTP za ocenu 6)
	usersURL := env.GetString("USERS_SERVICE_URL", "http://localhost:8081")                 // port 8081
	filesURL := env.GetString("FILES_SERVICE_URL", "http://localhost:8082")                 // port 8082
	sharingURL := env.GetString("SHARING_SERVICE_URL", "http://localhost:8083")             // port 8083
	notificationsURL := env.GetString("NOTIFICATIONS_SERVICE_URL", "http://localhost:8084") // port 8084
	analyticsURL := env.GetString("ANALYTICS_SERVICE_URL", "http://localhost:8085")         // port 8085

	mux := http.NewServeMux()

	// centralna konfiguracija HTTP klijenta / transporta za pozive ka mikroservisima (zahtev 2.6.1 / US 07.07)
	httpClientCfg := httpclient.LoadConfigFromEnv()
	proxyTransport := httpclient.NewTransport(httpClientCfg)

	// po jedan Circuit Breaker za svaki mikroservis (zahtev 2.6.4)
	cbCfg := circuitbreaker.LoadConfigFromEnv()
	serviceBreakers := map[string]*circuitbreaker.CircuitBreaker{
		"users-service":         circuitbreaker.New("users-service", cbCfg),
		"files-service":         circuitbreaker.New("files-service", cbCfg),
		"sharing-service":       circuitbreaker.New("sharing-service", cbCfg),
		"notifications-service": circuitbreaker.New("notifications-service", cbCfg),
		"analytics-service":     circuitbreaker.New("analytics-service", cbCfg),
	}

	// health check ruta za sam api-gateway (GET https://localhost:8080/health)
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		protocol := "http"
		if r.TLS != nil {
			protocol = "https"
		}
		cbStats := make(map[string]circuitbreaker.Stats, len(serviceBreakers))
		for name, cb := range serviceBreakers {
			cbStats[name] = cb.Stats()
		}
		commonhttp.WriteSuccess(w, http.StatusOK, "api-gateway je aktivan", map[string]interface{}{
			"service":         "api-gateway",
			"protocol":        protocol,
			"time":            time.Now().Format(time.RFC3339),
			"circuitBreakers": cbStats,
		})
	})

	// inicijalizacija proxy-ja za svaki mikroservis
	usersProxy := newServiceProxy(usersURL, "users-service", proxyTransport, httpClientCfg, serviceBreakers["users-service"])
	filesProxy := newServiceProxy(filesURL, "files-service", proxyTransport, httpClientCfg, serviceBreakers["files-service"])
	sharingProxy := newServiceProxy(sharingURL, "sharing-service", proxyTransport, httpClientCfg, serviceBreakers["sharing-service"])
	notificationsProxy := newServiceProxy(notificationsURL, "notifications-service", proxyTransport, httpClientCfg, serviceBreakers["notifications-service"])
	analyticsProxy := newServiceProxy(analyticsURL, "analytics-service", proxyTransport, httpClientCfg, serviceBreakers["analytics-service"])

	// mapiranje ruta: sve sto stigne na /api/auth/* i /api/users/* ide na users-service (:8081)
	mux.Handle("/api/auth/", usersProxy)
	mux.Handle("/api/auth", usersProxy)
	mux.Handle("/api/users/", usersProxy)
	mux.Handle("/api/users", usersProxy)

	// files-service rute (:8082)
	mux.Handle("/api/files/", filesProxy)
	mux.Handle("/api/files", filesProxy)
	mux.Handle("/api/folders/", filesProxy)
	mux.Handle("/api/folders", filesProxy)

	// ostali servisi
	mux.Handle("/api/sharing/", sharingProxy)
	mux.Handle("/api/sharing", sharingProxy)
	mux.Handle("/api/groups/", sharingProxy)
	mux.Handle("/api/groups", sharingProxy)
	mux.Handle("/api/notifications/", notificationsProxy)
	mux.Handle("/api/notifications", notificationsProxy)
	mux.Handle("/api/analytics/", analyticsProxy)
	mux.Handle("/api/analytics", analyticsProxy)

	// eksplicitan timeout za vracanje odgovora korisniku (zahtev 2.6.6 / US 07.05)
	responseTimeout := commonhttp.LoadResponseTimeout("API_GATEWAY_RESPONSE_TIMEOUT_MS", 10000)

	handlerChain := commonhttp.CORSMiddleware(
		frontendURL,
		SecurityAndMethodMiddleware(
			rateLimiter.Middleware(
				commonhttp.ResponseTimeoutMiddleware(responseTimeout, mux),
			),
		),
	)

	server := &http.Server{
		Addr:         ":" + port,
		Handler:      handlerChain,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: responseTimeout + 5*time.Second,
		IdleTimeout:  60 * time.Second,
	}

	if tlsEnabled {
		tlsCfg, err := EnsureTLSCertificate(tlsCertFile, tlsKeyFile)
		if err != nil {
			log.Fatalf("[API-GATEWAY] Greska pri inicijalizaciji TLS sertifikata: %v", err)
		}
		server.TLSConfig = tlsCfg

		log.Printf("[API-GATEWAY] Pokrenut preko HTTPS-a na https://localhost:%s (Users -> %s, Files -> %s, RateLimit: %d req/%s, Auth: %d req/%s)",
			port, usersURL, filesURL, rateLimitMax, rateLimitWindow, rateLimitAuthMax, rateLimitWindow)
		if err := server.ListenAndServeTLS("", ""); err != nil {
			log.Fatalf("[API-GATEWAY] Greska pri pokretanju HTTPS servera: %v", err)
		}
		return
	}

	log.Printf("[API-GATEWAY] Pokrenut preko HTTP-a na http://localhost:%s (Users -> %s, Files -> %s)",
		port, usersURL, filesURL)
	if err := server.ListenAndServe(); err != nil {
		log.Fatalf("[API-GATEWAY] Greska pri pokretanju servera: %v", err)
	}
}
