package client

import (
	"context"
	"errors"
	"testing"
)

type stubQuotaClient struct {
	quotaResp   *QuotaInfo
	getErr      error
	updateErr   error
	updateCalls int
	lastSynced  int64
}

func (s *stubQuotaClient) GetUserQuota(_ context.Context, _ string) (*QuotaInfo, error) {
	if s.getErr != nil {
		return nil, s.getErr
	}
	return s.quotaResp, nil
}

func (s *stubQuotaClient) UpdateQuotaUsed(_ context.Context, _ string, quotaUsed int64) error {
	s.updateCalls++
	if s.updateErr != nil {
		return s.updateErr
	}
	s.lastSynced = quotaUsed
	return nil
}

func TestFallbackQuotaClient_DetectsUnavailableOnGetQuota(t *testing.T) {
	stub := &stubQuotaClient{
		getErr: ErrUsersServiceUnavailable,
	}
	fc := NewFallbackQuotaClient(stub)

	info, err := fc.GetUserQuota(context.Background(), "user-1")
	if info != nil {
		t.Fatalf("ocekivano nil za quota info kada je users-service nedostupan")
	}
	if !errors.Is(err, ErrUsersServiceUnavailable) {
		t.Fatalf("ocekivana greska ErrUsersServiceUnavailable, dobijeno: %v", err)
	}
}

func TestFallbackQuotaClient_DefersSyncAndFlushesOnRecovery(t *testing.T) {
	stub := &stubQuotaClient{
		updateErr: ErrUsersServiceUnavailable,
	}
	fc := NewFallbackQuotaClient(stub)

	// 1. users-service nedostupan -> fallback cuva azuriranje u pendingSyncs
	err := fc.UpdateQuotaUsed(context.Background(), "user-1", 4096)
	if !errors.Is(err, ErrQuotaSyncDeferred) {
		t.Fatalf("ocekivano ErrQuotaSyncDeferred, dobijeno: %v", err)
	}

	pending, ok := fc.HasPendingSync("user-1")
	if !ok || pending != 4096 {
		t.Fatalf("ocekivano pending sync 4096 B, dobijeno %d (ok=%v)", pending, ok)
	}

	// 2. users-service se oporavlja -> sledeci GetUserQuota automatski sinhronizuje odlozeno zauzece
	stub.updateErr = nil
	stub.quotaResp = &QuotaInfo{UserID: "user-1", QuotaLimit: 104857600, QuotaUsed: 0}

	info, err := fc.GetUserQuota(context.Background(), "user-1")
	if err != nil {
		t.Fatalf("neocekivana greska nakon oporavka servisa: %v", err)
	}
	if info.QuotaLimit != 104857600 {
		t.Errorf("ocekivan QuotaLimit 104857600, dobijen %d", info.QuotaLimit)
	}
	if stub.lastSynced != 4096 {
		t.Errorf("ocekivano da odlozena sinhronizacija posalje 4096 B, poslato %d", stub.lastSynced)
	}
	if _, stillPending := fc.HasPendingSync("user-1"); stillPending {
		t.Errorf("pendingSync mora biti obrisan nakon uspesne sinhronizacije")
	}
}
