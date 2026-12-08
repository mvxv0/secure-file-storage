package httputil

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	// HeaderRequestDeadline prenosi krajnji rok obrade zahteva izmedju servisa (Unix vreme u milisekundama).
	HeaderRequestDeadline = "X-Request-Deadline"
	// HeaderProcessingAborted oznacava da je upstream servis odustao od obrade jer je rok istekao.
	HeaderProcessingAborted = "X-Processing-Aborted"
)

// ErrProcessingAborted oznacava kontrolisani prekid obrade kada je rok za odgovor vec istekao (zahtev 2.6.7 / US 07.06).
var ErrProcessingAborted = errors.New("obrada zahteva je prekinuta jer je istekao rok za odgovor")

// PropagateDeadline upisuje rok iz konteksta (ctx.Deadline) u HTTP zaglavlje X-Request-Deadline
// kako bi zavisni/upstream servis znao preostali budzet vremena.
func PropagateDeadline(ctx context.Context, req *http.Request) {
	if ctx == nil || req == nil {
		return
	}
	if deadline, ok := ctx.Deadline(); ok {
		req.Header.Set(HeaderRequestDeadline, strconv.FormatInt(deadline.UnixMilli(), 10))
	}
}

// ParseDeadlineHeader cita i parsira X-Request-Deadline zaglavlje (podrzava Unix milisekunde i RFC3339).
func ParseDeadlineHeader(r *http.Request) (time.Time, bool) {
	if r == nil {
		return time.Time{}, false
	}
	raw := strings.TrimSpace(r.Header.Get(HeaderRequestDeadline))
	if raw == "" {
		return time.Time{}, false
	}

	if ms, err := strconv.ParseInt(raw, 10, 64); err == nil && ms > 0 {
		return time.UnixMilli(ms).UTC(), true
	}
	if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return parsed.UTC(), true
	}
	if parsed, err := time.Parse(time.RFC3339, raw); err == nil {
		return parsed.UTC(), true
	}
	return time.Time{}, false
}

// EffectiveDeadline racuna efektivni rok obrade zahteva uzimajuci raniji rok izmedju lokalnog timeout-a
// i prosledjenog X-Request-Deadline zaglavlja. Vraca (deadline, alreadyExpired, fromHeader).
func EffectiveDeadline(r *http.Request, localTimeout time.Duration, now time.Time) (time.Time, bool, bool) {
	localDeadline := now.Add(localTimeout)
	if incoming, ok := ParseDeadlineHeader(r); ok {
		if !incoming.After(now) {
			return incoming, true, true
		}
		if localTimeout <= 0 || incoming.Before(localDeadline) {
			return incoming, false, true
		}
	}
	return localDeadline, false, false
}

// CheckDeadline proverava da li je rok obrade istekao (ili je zahtev otkazan) pre nastavka naredne faze obrade.
// Ukoliko jeste, evidentira prekid u logu i vraca ErrProcessingAborted kako servis ne bi trosio resurse.
func CheckDeadline(ctx context.Context, serviceName, stage string) error {
	if ctx == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		log.Printf("[UPSTREAM-ABORT] [%s] Prekid obrade u fazi '%s' jer je istekao rok ili je zahtev otkazan (%v)",
			serviceName, stage, err)
		return fmt.Errorf("%w (%s/%s): %w", ErrProcessingAborted, serviceName, stage, err)
	}
	return nil
}

// WriteAbortedResponse vraca kontrolisan 504 Gateway Timeout odgovor kada je upstream obrada prekinuta zbog isteka roka.
func WriteAbortedResponse(w http.ResponseWriter, serviceName, stage string) {
	w.Header().Set(HeaderProcessingAborted, "true")
	w.Header().Set("X-Response-Timeout-Exceeded", "true")
	WriteError(
		w,
		http.StatusGatewayTimeout,
		fmt.Sprintf("Obrada zahteva u servisu '%s' (%s) je prekinuta jer je istekao rok za odgovor.", serviceName, stage),
	)
}
