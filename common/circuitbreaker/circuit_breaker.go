package circuitbreaker

import (
	"errors"
	"log"
	"sync"
	"time"

	"github.com/mvxv0/secure-file-storage/common/env"
)

// State predstavlja jedno od tri stanja Circuit Breaker-a.
type State string

const (
	StateClosed   State = "closed"    // Normalan rad — zahtevi prolaze
	StateOpen     State = "open"      // Osigurac iskocio — zahtevi se odmah odbijaju (fail-fast)
	StateHalfOpen State = "half-open" // Proba oporavka — pusta se ogranicen broj probnih zahteva
)

// ErrCircuitOpen se vraca kada je osigurac otvoren i zahtev se ne salje zavisnom servisu.
var ErrCircuitOpen = errors.New("circuit breaker je otvoren — zavisni servis je privremeno izolovan")

// Config sadrzi podesive parametre Circuit Breaker-a (ucitavaju se iz .env fajla).
type Config struct {
	FailureThreshold    int           // Broj uzastopnih gresaka pre prelaska u OPEN
	OpenTimeout         time.Duration // Koliko dugo osigurac ostaje u OPEN stanju pre probe oporavka
	HalfOpenMaxRequests int           // Broj probnih zahteva dozvoljenih u HALF-OPEN stanju
}

// DefaultConfig vraca podrazumevane vrednosti parametara Circuit Breaker-a.
func DefaultConfig() Config {
	return Config{
		FailureThreshold:    3,
		OpenTimeout:         30 * time.Second,
		HalfOpenMaxRequests: 1,
	}
}

// LoadConfigFromEnv ucitava parametre Circuit Breaker-a iz .env konfiguracije.
func LoadConfigFromEnv() Config {
	def := DefaultConfig()

	threshold := env.GetInt("CB_FAILURE_THRESHOLD", def.FailureThreshold)
	if threshold < 1 {
		threshold = def.FailureThreshold
	}

	openSec := env.GetInt("CB_OPEN_TIMEOUT_SECONDS", int(def.OpenTimeout.Seconds()))
	if openSec < 1 {
		openSec = int(def.OpenTimeout.Seconds())
	}

	halfOpenMax := env.GetInt("CB_HALF_OPEN_MAX_REQUESTS", def.HalfOpenMaxRequests)
	if halfOpenMax < 1 {
		halfOpenMax = def.HalfOpenMaxRequests
	}

	return Config{
		FailureThreshold:    threshold,
		OpenTimeout:         time.Duration(openSec) * time.Second,
		HalfOpenMaxRequests: halfOpenMax,
	}
}

// Stats predstavlja trenutno stanje i brojac jednog Circuit Breaker-a (koristi se za /health i dijagnostiku).
type Stats struct {
	Name                string `json:"name"`
	State               State  `json:"state"`
	ConsecutiveFailures int    `json:"consecutiveFailures"`
	FailureThreshold    int    `json:"failureThreshold"`
	OpenUntil           string `json:"openUntil,omitempty"`
}

// CircuitBreaker implementira obrazac Circuit Breaker (Closed -> Open -> Half-Open) bezbedan za konkurentan rad.
type CircuitBreaker struct {
	name string
	cfg  Config

	mu                  sync.Mutex
	state               State
	consecutiveFailures int
	openedAt            time.Time
	halfOpenInFlight    int
	halfOpenSuccesses   int
}

// New kreira novu instancu Circuit Breaker-a u pocetnom CLOSED stanju.
func New(name string, cfg Config) *CircuitBreaker {
	def := DefaultConfig()
	if cfg.FailureThreshold < 1 {
		cfg.FailureThreshold = def.FailureThreshold
	}
	if cfg.OpenTimeout <= 0 {
		cfg.OpenTimeout = def.OpenTimeout
	}
	if cfg.HalfOpenMaxRequests < 1 {
		cfg.HalfOpenMaxRequests = def.HalfOpenMaxRequests
	}

	return &CircuitBreaker{
		name:  name,
		cfg:   cfg,
		state: StateClosed,
	}
}

// Allow proverava da li zahtev sme da prodje ka zavisnom servisu.
// Ako je osigurac otvoren i nije istekao OpenTimeout, vraca false (fail-fast).
func (cb *CircuitBreaker) Allow() bool {
	cb.mu.Lock()
	defer cb.mu.Unlock()

	switch cb.state {
	case StateClosed:
		return true

	case StateOpen:
		// Ako je proslo vreme hladjenja (OpenTimeout), prelazimo u HALF-OPEN i pustamo probni zahtev
		if time.Since(cb.openedAt) >= cb.cfg.OpenTimeout {
			cb.state = StateHalfOpen
			cb.halfOpenInFlight = 1
			cb.halfOpenSuccesses = 0
			log.Printf("[CIRCUIT-BREAKER] [%s] OPEN -> HALF-OPEN (pokrece se probni zahtev za oporavak)", cb.name)
			return true
		}
		return false

	case StateHalfOpen:
		// U HALF-OPEN stanju pustamo najvise HalfOpenMaxRequests istovremenih probnih zahteva
		if cb.halfOpenInFlight < cb.cfg.HalfOpenMaxRequests {
			cb.halfOpenInFlight++
			return true
		}
		return false

	default:
		return true
	}
}

// RecordSuccess belezi uspesan poziv zavisnog servisa.
// U CLOSED stanju resetuje brojac gresaka; u HALF-OPEN stanju zatvara osigurac (oporavak).
func (cb *CircuitBreaker) RecordSuccess() {
	cb.mu.Lock()
	defer cb.mu.Unlock()

	switch cb.state {
	case StateClosed:
		cb.consecutiveFailures = 0

	case StateHalfOpen:
		if cb.halfOpenInFlight > 0 {
			cb.halfOpenInFlight--
		}
		cb.halfOpenSuccesses++
		if cb.halfOpenSuccesses >= cb.cfg.HalfOpenMaxRequests {
			cb.state = StateClosed
			cb.consecutiveFailures = 0
			cb.halfOpenInFlight = 0
			cb.halfOpenSuccesses = 0
			log.Printf("[CIRCUIT-BREAKER] [%s] HALF-OPEN -> CLOSED (servis se oporavio)", cb.name)
		}
	}
}

// RecordFailure belezi neuspesan poziv zavisnog servisa (mrezna greska, timeout ili 5xx).
// Kada broj uzastopnih gresaka dostigne FailureThreshold (ili padne probni zahtev u HALF-OPEN),
// osigurac prelazi u OPEN stanje.
func (cb *CircuitBreaker) RecordFailure() {
	cb.mu.Lock()
	defer cb.mu.Unlock()

	switch cb.state {
	case StateClosed:
		cb.consecutiveFailures++
		if cb.consecutiveFailures >= cb.cfg.FailureThreshold {
			cb.state = StateOpen
			cb.openedAt = time.Now()
			log.Printf("[CIRCUIT-BREAKER] [%s] CLOSED -> OPEN (uzastopne greske: %d/%d, izolovan na %s)",
				cb.name, cb.consecutiveFailures, cb.cfg.FailureThreshold, cb.cfg.OpenTimeout)
		}

	case StateHalfOpen:
		cb.state = StateOpen
		cb.openedAt = time.Now()
		cb.halfOpenInFlight = 0
		cb.halfOpenSuccesses = 0
		log.Printf("[CIRCUIT-BREAKER] [%s] HALF-OPEN -> OPEN (probni zahtev nije uspeo, ponovo izolovan na %s)",
			cb.name, cb.cfg.OpenTimeout)
	}
}

// State vraca trenutno stanje osiguraca (uzimajuci u obzir eventualni istek OpenTimeout-a).
func (cb *CircuitBreaker) State() State {
	cb.mu.Lock()
	defer cb.mu.Unlock()

	if cb.state == StateOpen && time.Since(cb.openedAt) >= cb.cfg.OpenTimeout {
		return StateHalfOpen
	}
	return cb.state
}

// Stats vraca strukturu sa trenutnim stanjem osiguraca za /health prikaz.
func (cb *CircuitBreaker) Stats() Stats {
	cb.mu.Lock()
	defer cb.mu.Unlock()

	effectiveState := cb.state
	openUntil := ""
	if cb.state == StateOpen {
		until := cb.openedAt.Add(cb.cfg.OpenTimeout)
		if time.Now().After(until) {
			effectiveState = StateHalfOpen
		} else {
			openUntil = until.Format(time.RFC3339)
		}
	}

	return Stats{
		Name:                cb.name,
		State:               effectiveState,
		ConsecutiveFailures: cb.consecutiveFailures,
		FailureThreshold:    cb.cfg.FailureThreshold,
		OpenUntil:           openUntil,
	}
}

