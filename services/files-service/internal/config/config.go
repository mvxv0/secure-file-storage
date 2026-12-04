package config

import (
	"strings"

	"github.com/mvxv0/secure-file-storage/common/env"
	"github.com/mvxv0/secure-file-storage/common/httpclient"
)

type Config struct {
	Port                string
	MongoURI            string
	MongoDBName         string
	JWTSecret           string
	StorageBackend      string
	StorageDir          string
	MinioEndpoint       string
	MinioAccessKey      string
	MinioSecretKey      string
	MinioBucket         string
	MinioUseSSL         bool
	DefaultStorageQuota int64
	UsersServiceURL     string
	HTTPClient          httpclient.Config
}

func Load() *Config {
	env.Load()

	return &Config{
		Port:                env.GetString("FILES_SERVICE_PORT", "8082"),
		MongoURI:            env.GetString("MONGO_URI", "mongodb://admin:password@localhost:27017"),
		MongoDBName:         env.GetString("MONGO_DB_FILES", "files_db"),
		JWTSecret:           env.GetString("JWT_SECRET", ""),
		StorageBackend:      strings.ToLower(strings.TrimSpace(env.GetString("STORAGE_BACKEND", "minio"))),
		StorageDir:          env.GetString("FILES_STORAGE_DIR", "uploads"),
		MinioEndpoint:       env.GetString("MINIO_ENDPOINT", "localhost:9000"),
		MinioAccessKey:      env.GetString("MINIO_USER", "minioadmin"),
		MinioSecretKey:      env.GetString("MINIO_PASSWORD", "password"),
		MinioBucket:         env.GetString("MINIO_BUCKET", "files-bucket"),
		MinioUseSSL:         strings.EqualFold(strings.TrimSpace(env.GetString("MINIO_USE_SSL", "false")), "true"),
		DefaultStorageQuota: env.GetInt64("DEFAULT_STORAGE_QUOTA_BYTES", 104857600), // 100 MB
		UsersServiceURL:     env.GetString("USERS_SERVICE_URL", "http://localhost:8081"),
		HTTPClient:          httpclient.LoadConfigFromEnv(),
	}
}
