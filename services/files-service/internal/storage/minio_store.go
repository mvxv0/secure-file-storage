package storage

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// MinioConfig sadrzi parametre za povezivanje na MinIO S3-kompatibilni object store
type MinioConfig struct {
	Endpoint  string
	AccessKey string
	SecretKey string
	Bucket    string
	UseSSL    bool
}

// MinioStore implementira ObjectStore interfejs cuvajuci binarni sadrzaj datoteka u MinIO object store-u.
type MinioStore struct {
	client      *minio.Client
	endpoint    string
	bucket      string
	bucketMu    sync.Mutex
	bucketReady bool
}

// NewMinioStore inicijalizuje MinIO klijent sa prosledjenim HTTP transportom i proverava/kreira bucket.
func NewMinioStore(ctx context.Context, cfg MinioConfig, transport http.RoundTripper) (*MinioStore, error) {
	endpoint := strings.TrimSpace(cfg.Endpoint)
	endpoint = strings.TrimPrefix(endpoint, "http://")
	endpoint = strings.TrimPrefix(endpoint, "https://")
	if endpoint == "" {
		endpoint = "localhost:9000"
	}

	bucket := strings.TrimSpace(cfg.Bucket)
	if bucket == "" {
		bucket = "files-bucket"
	}

	opts := &minio.Options{
		Creds:        credentials.NewStaticV4(strings.TrimSpace(cfg.AccessKey), strings.TrimSpace(cfg.SecretKey), ""),
		Secure:       cfg.UseSSL,
		BucketLookup: minio.BucketLookupPath,
	}
	if transport != nil {
		opts.Transport = transport
	}

	client, err := minio.New(endpoint, opts)
	if err != nil {
		return nil, fmt.Errorf("neuspesna inicijalizacija MinIO klijenta: %w", err)
	}

	store := &MinioStore{
		client:   client,
		endpoint: endpoint,
		bucket:   bucket,
	}

	if err := store.EnsureBucket(ctx); err != nil {
		return store, fmt.Errorf("MinIO bucket '%s' trenutno nije dostupan (%s): %w", bucket, endpoint, err)
	}

	return store, nil
}

// EnsureBucket proverava da li ciljani bucket postoji u MinIO-u i kreira ga ako ne postoji.
func (s *MinioStore) EnsureBucket(ctx context.Context) error {
	s.bucketMu.Lock()
	defer s.bucketMu.Unlock()

	if s.bucketReady {
		return nil
	}

	exists, err := s.client.BucketExists(ctx, s.bucket)
	if err != nil {
		return fmt.Errorf("greska pri proveri MinIO bucket-a '%s': %w", s.bucket, err)
	}
	if !exists {
		if err := s.client.MakeBucket(ctx, s.bucket, minio.MakeBucketOptions{}); err != nil {
			// provera u slucaju konkurentnog kreiranja
			existsNow, checkErr := s.client.BucketExists(ctx, s.bucket)
			if checkErr != nil || !existsNow {
				return fmt.Errorf("greska pri kreiranju MinIO bucket-a '%s': %w", s.bucket, err)
			}
		}
	}

	s.bucketReady = true
	return nil
}

// PutObject upisuje binarni sadrzaj datoteke u MinIO pod prosledjenom referencom (objectKey).
func (s *MinioStore) PutObject(ctx context.Context, objectKey string, data []byte, contentType string) error {
	cleanKey, err := normalizeObjectKey(objectKey)
	if err != nil {
		return err
	}

	if err := s.EnsureBucket(ctx); err != nil {
		return err
	}

	ct := strings.TrimSpace(contentType)
	if ct == "" {
		ct = "application/octet-stream"
	}

	reader := bytes.NewReader(data)
	_, err = s.client.PutObject(ctx, s.bucket, cleanKey, reader, int64(len(data)), minio.PutObjectOptions{
		ContentType: ct,
	})
	if err != nil {
		return fmt.Errorf("greska pri upisu objekta '%s' u MinIO: %w", cleanKey, err)
	}
	return nil
}

// GetObject pronalazi i vraca binarni sadrzaj datoteke iz MinIO-a na osnovu reference (objectKey).
func (s *MinioStore) GetObject(ctx context.Context, objectKey string) ([]byte, error) {
	cleanKey, err := normalizeObjectKey(objectKey)
	if err != nil {
		return nil, err
	}

	obj, err := s.client.GetObject(ctx, s.bucket, cleanKey, minio.GetObjectOptions{})
	if err != nil {
		return nil, mapMinioError(cleanKey, err)
	}
	defer obj.Close()

	data, err := io.ReadAll(obj)
	if err != nil {
		return nil, mapMinioError(cleanKey, err)
	}
	return data, nil
}

// DeleteObject brise objekat iz MinIO-a na osnovu reference (objectKey).
func (s *MinioStore) DeleteObject(ctx context.Context, objectKey string) error {
	cleanKey, err := normalizeObjectKey(objectKey)
	if err != nil {
		return err
	}

	err = s.client.RemoveObject(ctx, s.bucket, cleanKey, minio.RemoveObjectOptions{})
	if err != nil {
		errResp := minio.ToErrorResponse(err)
		if errResp.Code == "NoSuchKey" || errResp.StatusCode == http.StatusNotFound {
			return nil
		}
		return fmt.Errorf("greska pri brisanju objekta '%s' iz MinIO-a: %w", cleanKey, err)
	}
	return nil
}

// Ping proverava dostupnost MinIO object store-a za /health rutu.
func (s *MinioStore) Ping(ctx context.Context) error {
	exists, err := s.client.BucketExists(ctx, s.bucket)
	if err != nil {
		return err
	}
	if !exists {
		return s.EnsureBucket(ctx)
	}
	return nil
}

func (s *MinioStore) BucketName() string {
	return s.bucket
}

func (s *MinioStore) Endpoint() string {
	return s.endpoint
}

func mapMinioError(objectKey string, err error) error {
	errResp := minio.ToErrorResponse(err)
	if errResp.Code == "NoSuchKey" || errResp.Code == "NoSuchBucket" || errResp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("%w (%s)", ErrObjectNotFound, objectKey)
	}
	return fmt.Errorf("greska pri citanju objekta '%s' iz MinIO-a: %w", objectKey, err)
}
