package client

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"sync"
	"time"
)

var (
	// ErrQuotaSyncDeferred oznacava da sinhronizacija zauzeca ka users-service trenutno nije uspela,
	// pa je fallback sacuvao azuriranje za naknadnu sinhronizaciju cim servis ponovo bude dostupan.
	ErrQuotaSyncDeferred = errors.New("sinhronizacija zauzeca kvote sa users-service je odlozena (fallback)")
)

// IsDependencyUnavailable prepoznaje da zavisni servis nije dostupan (mrezna greska, timeout ili 5xx nedostupnost).
func IsDependencyUnavailable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrUsersServiceUnavailable) || errors.Is(err, ErrUsersServiceTimeout) || errors.Is(err, context.DeadlineExceeded) {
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
	mu           sync.RWMutex
	lastKnown    map[string]cachedQuotaEntry
	pendingSyncs map[string]int64
}

func NewFallbackQuotaClient(primary QuotaClient) *FallbackQuotaClient {
	return &FallbackQuotaClient{
		primary:      primary,
		lastKnown:    make(map[string]cachedQuotaEntry),
		pendingSyncs: make(map[string]int64),
	}
}

// GetUserQuota poziva primarni users-service i primenjuje fallback obradu u slucaju nedostupnosti.
func (f *FallbackQuotaClient) GetUserQuota(ctx context.Context, userID string) (*QuotaInfo, error) {
	if f.primary == nil {
		return nil, ErrUsersServiceUnavailable
	}

	info, err := f.primary.GetUserQuota(ctx, userID)
	if err != nil {
		if IsDependencyUnavailable(err) {
			log.Printf("[FILES-SERVICE] [FALLBACK] users-service nije dostupan pri proveri kvote za korisnika %s: %v", userID, err)
			return nil, fmt.Errorf("%w: provera kvote trenutno nije moguca", ErrUsersServiceUnavailable)
		}
		return nil, err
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

// UpdateQuotaUsed sinhronizuje zauzece sa users-service-om; ako servis ne odgovara, aktivira fallback
// koji pamti najnovije zauzece u pendingSyncs za naknadnu sinhronizaciju.
func (f *FallbackQuotaClient) UpdateQuotaUsed(ctx context.Context, userID string, quotaUsed int64) error {
	if f.primary == nil {
		f.recordPendingSync(userID, quotaUsed)
		return ErrQuotaSyncDeferred
	}

	err := f.primary.UpdateQuotaUsed(ctx, userID, quotaUsed)
	if err != nil {
		if IsDependencyUnavailable(err) {
			f.recordPendingSync(userID, quotaUsed)
			log.Printf("[FILES-SERVICE] [FALLBACK] users-service nije dostupan pri azuriranju zauzeca (%d B) za korisnika %s — sacuvano za naknadnu sinhronizaciju", quotaUsed, userID)
			return ErrQuotaSyncDeferred
		}
		return err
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
