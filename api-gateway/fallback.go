package main

import (
	"errors"
	"fmt"
	"log"
	"net/http"

	"github.com/mvxv0/secure-file-storage/common/circuitbreaker"
	"github.com/mvxv0/secure-file-storage/common/httpclient"
	commonhttp "github.com/mvxv0/secure-file-storage/common/httputil"
)

type serviceFallbackMeta struct {
	displayName   string
	availableHint string
}

var serviceFallbackConfig = map[string]serviceFallbackMeta{
	"users-service": {
		displayName:   "Servis za korisnike (users-service)",
		availableHint: "Pregled postojecih foldera, datoteka i notifikacija nastavlja da radi normalno.",
	},
	"files-service": {
		displayName:   "Servis za datoteke (files-service)",
		availableHint: "Upravljanje nalogom, zahtevima za kvotu i notifikacijama nastavlja da radi normalno.",
	},
	"notifications-service": {
		displayName:   "Servis za notifikacije (notifications-service)",
		availableHint: "Upravljanje folderima, otpremanje datoteka i nalog nastavljaju da rade normalno.",
	},
	"sharing-service": {
		displayName:   "Servis za deljenje sadrzaja (sharing-service)",
		availableHint: "Rad sa sopstvenim folderima, datotekama i nalogom nastavlja da radi normalno.",
	},
	"analytics-service": {
		displayName:   "Servis za analitiku (analytics-service)",
		availableHint: "Rad sa datotekama, folderima, notifikacijama i nalogom nastavlja da radi normalno.",
	},
}

// isTimeoutError proverava da li je greska posledica isteka vremena cekanja (timeout)
func isTimeoutError(err error) bool {
	return httpclient.IsTimeoutError(err)
}

// HandleServiceFallback obradjuje nedostupnost, iscrpljene retry pokusaje ili timeout zavisnog mikroservisa na API Gateway-u.
// Vraca kontrolisan JSON odgovor sa jasnom porukom i zaglavljem X-Fallback-Applied: true, bez laznog prijavljivanja uspeha.
func HandleServiceFallback(w http.ResponseWriter, r *http.Request, serviceName string, err error) {
	meta, ok := serviceFallbackConfig[serviceName]
	if !ok {
		meta = serviceFallbackMeta{
			displayName:   fmt.Sprintf("Servis '%s'", serviceName),
			availableHint: "Ostale funkcionalnosti sistema koje ne zavise od ovog servisa nastavljaju da rade normalno.",
		}
	}

	status := http.StatusServiceUnavailable
	reason := "service_unavailable"
	msg := fmt.Sprintf("%s trenutno nije dostupan. %s", meta.displayName, meta.availableHint)
	retryExhausted := errors.Is(err, httpclient.ErrRetryExhausted)

	if errors.Is(err, circuitbreaker.ErrCircuitOpen) {
		status = http.StatusServiceUnavailable
		reason = "circuit_open"
		msg = fmt.Sprintf("%s je privremeno izolovan (Circuit Breaker je otvoren zbog ucestalih gresaka). %s", meta.displayName, meta.availableHint)
		w.Header().Set("X-Circuit-Breaker", string(circuitbreaker.StateOpen))
	} else if isTimeoutError(err) {
		status = http.StatusGatewayTimeout
		reason = "timeout"
		if retryExhausted {
			msg = fmt.Sprintf("%s nije odgovorio u predvidjenom vremenu ni nakon ponovljenih pokusaja. %s", meta.displayName, meta.availableHint)
			w.Header().Set("X-Retry-Exhausted", "true")
		} else {
			msg = fmt.Sprintf("%s nije odgovorio u predvidjenom vremenu. %s", meta.displayName, meta.availableHint)
		}
	} else if retryExhausted {
		status = http.StatusServiceUnavailable
		reason = "retry_exhausted"
		msg = fmt.Sprintf("%s trenutno nije dostupan ni nakon vise pokusaja ponovnog slanja zahteva. %s", meta.displayName, meta.availableHint)
		w.Header().Set("X-Retry-Exhausted", "true")
	}

	log.Printf("[API-GATEWAY] [FALLBACK] Aktiviran fallback (%s) za %s na ruti %s %s: %v",
		reason, serviceName, r.Method, r.URL.Path, err)

	commonhttp.WriteFallback(w, status, serviceName, msg, map[string]interface{}{
		"reason":         reason,
		"retryExhausted": retryExhausted,
		"availableHint":  meta.availableHint,
		"path":           r.URL.Path,
	})
}
