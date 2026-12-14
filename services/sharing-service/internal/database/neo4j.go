package database

import (
	"context"
	"fmt"
	"log"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// Neo4jDB enkapsulira konekciju (DriverWithContext) ka Neo4j graf bazi podataka.
type Neo4jDB struct {
	Driver neo4j.DriverWithContext
}

// Connect povezuje sharing-service na Neo4j graf bazu, proverava vezu i kreira jedinstvena ogranicenja (constraints).
func Connect(ctx context.Context, uri, user, password string) (*Neo4jDB, error) {
	driver, err := neo4j.NewDriverWithContext(uri, neo4j.BasicAuth(user, password, ""))
	if err != nil {
		return nil, fmt.Errorf("neuspesno kreiranje Neo4j drajvera (%s): %w", uri, err)
	}

	if err := driver.VerifyConnectivity(ctx); err != nil {
		_ = driver.Close(ctx)
		return nil, fmt.Errorf("Neo4j baza nije dostupna (%s): %w", uri, err)
	}

	db := &Neo4jDB{Driver: driver}
	if err := db.ensureConstraints(ctx); err != nil {
		log.Printf("[SHARING-SERVICE] Upozorenje pri kreiranju Neo4j constraint-ova: %v", err)
	}

	return db, nil
}

// ensureConstraints kreira uniqueness constraint-ove za kljucne cvorove u grafu pristupa.
func (db *Neo4jDB) ensureConstraints(ctx context.Context) error {
	queries := []string{
		"CREATE CONSTRAINT user_id_unique IF NOT EXISTS FOR (u:User) REQUIRE u.id IS UNIQUE",
		"CREATE CONSTRAINT group_id_unique IF NOT EXISTS FOR (g:Group) REQUIRE g.id IS UNIQUE",
		"CREATE CONSTRAINT file_id_unique IF NOT EXISTS FOR (f:File) REQUIRE f.id IS UNIQUE",
		"CREATE CONSTRAINT folder_id_unique IF NOT EXISTS FOR (d:Folder) REQUIRE d.id IS UNIQUE",
	}

	session := db.Driver.NewSession(ctx, neo4j.SessionConfig{AccessMode: neo4j.AccessModeWrite})
	defer session.Close(ctx)

	for _, q := range queries {
		if _, err := session.Run(ctx, q, nil); err != nil {
			return err
		}
	}
	return nil
}

// Ping proverava da li je Neo4j konekcija aktivna.
func (db *Neo4jDB) Ping(ctx context.Context) error {
	if db == nil || db.Driver == nil {
		return fmt.Errorf("Neo4j nije povezan")
	}
	return db.Driver.VerifyConnectivity(ctx)
}

// Close zatvara Neo4j drajver.
func (db *Neo4jDB) Close(ctx context.Context) {
	if db != nil && db.Driver != nil {
		_ = db.Driver.Close(ctx)
	}
}

