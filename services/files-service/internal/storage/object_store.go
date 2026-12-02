package storage

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

var (
	ErrObjectNotFound = errors.New("sadrzaj datoteke nije pronadjen u object store-u")
	ErrInvalidKey     = errors.New("referenca (kljuc) objekta ne sme biti prazna")
)

// ObjectStore definise interfejs za cuvanje binarnog sadrzaja datoteka
type ObjectStore interface {
	PutObject(ctx context.Context, objectKey string, data []byte, contentType string) error
	GetObject(ctx context.Context, objectKey string) ([]byte, error)
	DeleteObject(ctx context.Context, objectKey string) error
}

// HealthCheckableStore je opcioni interfejs za proveru dostupnosti object store-a (npr. MinIO).
type HealthCheckableStore interface {
	Ping(ctx context.Context) error
}

func normalizeObjectKey(objectKey string) (string, error) {
	cleanKey := strings.TrimLeft(strings.TrimSpace(objectKey), "/")
	if cleanKey == "" {
		return "", ErrInvalidKey
	}
	return cleanKey, nil
}

// LocalStore cuva binarni sadrzaj datoteka u uploads/ direktorijumu (fallback za lokalno testiranje)
type LocalStore struct {
	baseDir string
}

func NewLocalStore(baseDir string) *LocalStore {
	if strings.TrimSpace(baseDir) == "" {
		baseDir = "uploads"
	}
	_ = os.MkdirAll(baseDir, 0755)
	return &LocalStore{baseDir: baseDir}
}

func (s *LocalStore) PutObject(_ context.Context, objectKey string, data []byte, _ string) error {
	cleanKey, err := normalizeObjectKey(objectKey)
	if err != nil {
		return err
	}
	localPath := filepath.Join(s.baseDir, filepath.FromSlash(cleanKey))
	if err := os.MkdirAll(filepath.Dir(localPath), 0755); err != nil {
		return fmt.Errorf("greska pri kreiranju direktorijuma za skladistenje: %w", err)
	}
	return os.WriteFile(localPath, data, 0644)
}

func (s *LocalStore) GetObject(_ context.Context, objectKey string) ([]byte, error) {
	cleanKey, err := normalizeObjectKey(objectKey)
	if err != nil {
		return nil, err
	}
	localPath := filepath.Join(s.baseDir, filepath.FromSlash(cleanKey))
	data, err := os.ReadFile(localPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrObjectNotFound
		}
		return nil, err
	}
	return data, nil
}

func (s *LocalStore) DeleteObject(_ context.Context, objectKey string) error {
	cleanKey, err := normalizeObjectKey(objectKey)
	if err != nil {
		return err
	}
	localPath := filepath.Join(s.baseDir, filepath.FromSlash(cleanKey))
	_ = os.Remove(localPath)
	return nil
}
