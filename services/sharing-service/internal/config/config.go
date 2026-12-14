package config

import "github.com/mvxv0/secure-file-storage/common/env"

// Config sadrzi svu eksternu konfiguraciju za sharing-service (zahtev 2.4).
type Config struct {
	Port          string
	Neo4jURI      string
	Neo4jUser     string
	Neo4jPassword string
	JWTSecret     string
	NATSURL       string
}

func Load() *Config {
	env.Load()

	return &Config{
		Port:          env.GetString("SHARING_SERVICE_PORT", "8083"),
		Neo4jURI:      env.GetString("NEO4J_URI", "bolt://localhost:7687"),
		Neo4jUser:     env.GetString("NEO4J_USER", "neo4j"),
		Neo4jPassword: env.GetString("NEO4J_PASSWORD", "password"),
		JWTSecret:     env.GetString("JWT_SECRET", "dev-secret-key-promeni-u-produkciji"),
		NATSURL:       env.GetString("NATS_URL", "nats://localhost:4222"),
	}
}

