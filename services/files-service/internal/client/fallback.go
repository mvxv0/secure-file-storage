package client

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"sync"
	"time"

	"github.com/mvxv0/secure-file-storage/common/circuitbreaker"
	"github.com/mvxv0/secure-file-storage/common/httpclient"
)

var (
	// ErrQuotaSyncDeferred oznacava da sinhronizacija zauzeca ka users-service trenutno nije uspela,
	// pa je fallback sacuvao azuriranje za naknadnu sinhronizaciju cim servis ponovo bude dostupan.
	ErrQuotaSyncDeferred = errors.New("sinhronizacija zauzeca kvote sa users-service je odlozena (fallback)")
)

// IsDependencyUnavailable prepoznaje da zavisni servis nije dostupan (mrezna greska, timeout, iscrpljeni retry pokusaji ili 5xx).
func IsDependencyUnavailable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrUsersServiceUnavailable) ||
		errors.Is(err, ErrUsersServiceTimeout) ||
		errors.Is(err, httpclient.ErrRetryExhausted) ||
		errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr)
}

type cachedQuotaEntry struct {
	info      QuotaInfo
	updatedAt time.Time
}

// FallbackQuotaClient obavija primarni QuotaClient i implementira fallback logiku kada users-service ne odgovara (zahtev 2.6.3 / US 07.08):
//   - Za proveru kvote pre otpremanja (GetUserQuota): prepoznaje nedostupnost users-service-a i odbija operaciju
//     kontrolisanom greskom (ne dozvoljava lazni uspeh otpremanja bez potvrde kvote).
//   - Za azuriranje zauzeca nakon otpremanja (UpdateQuotaUsed): u slucaju nedostupnosti users-service-a,
//     belezi poslednje zauzece u lokalni red cekanja (pendingSyncs) i automatski ga sinhronizuje pri sledecem uspesnom kontaktu.
type FallbackQuotaClient struct {
	primary      QuotaClient
	cb           *circuitbreaker.CircuitBreaker
	mu           sync.RWMutex
	lastKnown    map[string]cachedQuotaEntry
	pendingSyncs map[string]int64
}

func NewFallbackQuotaClient(primary QuotaClient, cb *circuitbreaker.CircuitBreaker) *FallbackQuotaClient {
	return &FallbackQuotaClient{
		primary:      primary,
		cb:           cb,
		lastKnown:    make(map[string]cachedQuotaEntry),
		pendingSyncs: make(map[string]int64),
	}
}

// GetUserQuota poziva primarni users-service uz Circuit Breaker zastitu i fallback obradu.
func (f *FallbackQuotaClient) GetUserQuota(ctx context.Context, userID string) (*QuotaInfo, error) {
	if f.primary == nil {
		return nil, ErrUsersServiceUnavailable
	}

	if f.cb != nil && !f.cb.Allow() {
		log.Printf("[FILES-SERVICE] [CIRCUIT-BREAKER] Osigurac za users-service je otvoren — provera kvote za korisnika %s odmah odbijena (fail-fast)", userID)
		return nil, fmt.Errorf("%w: %v", ErrUsersServiceUnavailable, circuitbreaker.ErrCircuitOpen)
	}

	info, err := f.primary.GetUserQuota(ctx, userID)
	if err != nil {
		if IsDependencyUnavailable(err) {
			if f.cb != nil {
				f.cb.RecordFailure()
			}
			log.Printf("[FILES-SERVICE] [FALLBACK] users-service nije dostupan pri proveri kvote za korisnika %s: %v", userID, err)
			return nil, fmt.Errorf("%w: provera kvote trenutno nije moguca", ErrUsersServiceUnavailable)
		}
		if f.cb != nil {
			f.cb.RecordSuccess()
		}
		return nil, err
	}

	if f.cb != nil {
		f.cb.RecordSuccess()
	}

	f.mu.Lock()
	f.lastKnown[userID] = cachedQuotaEntry{
		info:      *info,
		updatedAt: time.Now().UTC(),
	}
	pendingBytes, hasPending := f.pendingSyncs[userID]
	f.mu.Unlock()

	// Ako je ranije postojala odlozena sinhronizacija zauzeca iz fallback-a, pokusaj odmah da je isporucis
	if hasPending {
		if syncErr := f.primary.UpdateQuotaUsed(ctx, userID, pendingBytes); syncErr == nil {
			f.mu.Lock()
			delete(f.pendingSyncs, userID)
			f.mu.Unlock()
			log.Printf("[FILES-SERVICE] [FALLBACK] Uspesno nadoknadjena odlozena sinhronizacija kvote (%d B) za korisnika %s", pendingBytes, userID)
		}
	}

	return info, nil
}

// UpdateQuotaUsed sinhronizuje zauzece sa users-service-om uz Circuit Breaker zastitu;
// ako servis ne odgovara ili je osigurac otvoren, pamti zauzece u pendingSyncs za naknadnu sinhronizaciju.
func (f *FallbackQuotaClient) UpdateQuotaUsed(ctx context.Context, userID string, quotaUsed int64) error {
	if f.primary == nil {
		f.recordPendingSync(userID, quotaUsed)
		return ErrQuotaSyncDeferred
	}

	if f.cb != nil && !f.cb.Allow() {
		f.recordPendingSync(userID, quotaUsed)
		log.Printf("[FILES-SERVICE] [CIRCUIT-BREAKER] Osigurac za users-service je otvoren — azuriranje zauzeca (%d B) za korisnika %s odlozeno (fail-fast)", quotaUsed, userID)
		return ErrQuotaSyncDeferred
	}

	err := f.primary.UpdateQuotaUsed(ctx, userID, quotaUsed)
	if err != nil {
		if IsDependencyUnavailable(err) {
			if f.cb != nil {
				f.cb.RecordFailure()
			}
			f.recordPendingSync(userID, quotaUsed)
			log.Printf("[FILES-SERVICE] [FALLBACK] users-service nije dostupan pri azuriranju zauzeca (%d B) za korisnika %s — sacuvano za naknadnu sinhronizaciju", quotaUsed, userID)
			return ErrQuotaSyncDeferred
		}
		if f.cb != nil {
			f.cb.RecordSuccess()
		}
		return err
	}

	if f.cb != nil {
		f.cb.RecordSuccess()
	}

	f.mu.Lock()
	delete(f.pendingSyncs, userID)
	if entry, ok := f.lastKnown[userID]; ok {
		entry.info.QuotaUsed = quotaUsed
		entry.updatedAt = time.Now().UTC()
		f.lastKnown[userID] = entry
	}
	f.mu.Unlock()

	return nil
}

func (f *FallbackQuotaClient) recordPendingSync(userID string, quotaUsed int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pendingSyncs[userID] = quotaUsed
}

// HasPendingSync vraca da li postoji odlozena sinhronizacija kvote za zadatog korisnika
func (f *FallbackQuotaClient) HasPendingSync(userID string) (int64, bool) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	val, ok := f.pendingSyncs[userID]
	return val, ok
}

// GetLastKnownQuota vraca poslednju poznatu kvotu korisnika (iskljucivo za informativni prikaz kada users-service nije dostupan)
func (f *FallbackQuotaClient) GetLastKnownQuota(userID string) (QuotaInfo, bool) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	entry, ok := f.lastKnown[userID]
	if !ok {
		return QuotaInfo{}, false
	}
	return entry.info, true
}
