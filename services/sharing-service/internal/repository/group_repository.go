package repository

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/mvxv0/secure-file-storage/services/sharing-service/internal/model"
	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

var (
	ErrDatabaseNotConnected = errors.New("Neo4j graf baza trenutno nije dostupna")
	ErrGroupAlreadyExists   = errors.New("vec imate grupu sa istim nazivom")
	ErrGroupNotFound        = errors.New("grupa nije pronadjena")
)

// GroupRepository obavlja sve Cypher upite nad Neo4j graf bazom za grupe i sinhronizaciju cvorova fajlova/foldera.
type GroupRepository struct {
	mu     sync.RWMutex
	driver neo4j.DriverWithContext
}

func NewGroupRepository(driver neo4j.DriverWithContext) *GroupRepository {
	return &GroupRepository{driver: driver}
}

func (r *GroupRepository) SetDriver(driver neo4j.DriverWithContext) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.driver = driver
}

func (r *GroupRepository) getDriver() (neo4j.DriverWithContext, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.driver == nil {
		return nil, ErrDatabaseNotConnected
	}
	return r.driver, nil
}

// CreateGroup kreira novu grupu i povezuje je sa vlasnikom relacijom (:User)-[:OWNS_GROUP]->(:Group).
func (r *GroupRepository) CreateGroup(ctx context.Context, ownerID, name string) (*model.Group, error) {
	driver, err := r.getDriver()
	if err != nil {
		return nil, err
	}

	session := driver.NewSession(ctx, neo4j.SessionConfig{AccessMode: neo4j.AccessModeWrite})
	defer session.Close(ctx)

	res, err := session.ExecuteWrite(ctx, func(tx neo4j.ManagedTransaction) (any, error) {
		// Provera da li isti vlasnik vec ima grupu sa istim nazivom (case-insensitive)
		dupCheck, err := tx.Run(ctx,
			`MATCH (u:User {id: $ownerId})-[:OWNS_GROUP]->(g:Group)
			 WHERE toLower(g.name) = toLower($name)
			 RETURN g.id LIMIT 1`,
			map[string]any{"ownerId": ownerID, "name": name},
		)
		if err != nil {
			return nil, err
		}
		if dupCheck.Next(ctx) {
			return nil, ErrGroupAlreadyExists
		}
		if err := dupCheck.Err(); err != nil {
			return nil, err
		}

		groupID := newID()
		now := time.Now().UTC()

		createRes, err := tx.Run(ctx,
			`MERGE (u:User {id: $ownerId})
			 CREATE (g:Group {id: $id, name: $name, ownerId: $ownerId, createdAt: $createdAt})
			 CREATE (u)-[:OWNS_GROUP]->(g)
			 RETURN g.id AS id, g.name AS name, g.ownerId AS ownerId, g.createdAt AS createdAt`,
			map[string]any{
				"ownerId":   ownerID,
				"id":        groupID,
				"name":      name,
				"createdAt": now.Format(time.RFC3339),
			},
		)
		if err != nil {
			return nil, err
		}
		if !createRes.Next(ctx) {
			if err := createRes.Err(); err != nil {
				return nil, err
			}
			return nil, fmt.Errorf("neuspesno kreiranje cvora grupe u Neo4j")
		}

		return &model.Group{
			ID:          groupID,
			Name:        name,
			OwnerID:     ownerID,
			MemberCount: 0,
			CreatedAt:   now,
		}, nil
	})
	if err != nil {
		return nil, err
	}

	return res.(*model.Group), nil
}

// FindByOwner vraca sve grupe ciji je vlasnik zadati korisnik, zajedno sa brojem clanova.
func (r *GroupRepository) FindByOwner(ctx context.Context, ownerID string) ([]model.Group, error) {
	driver, err := r.getDriver()
	if err != nil {
		return nil, err
	}

	session := driver.NewSession(ctx, neo4j.SessionConfig{AccessMode: neo4j.AccessModeRead})
	defer session.Close(ctx)

	res, err := session.ExecuteRead(ctx, func(tx neo4j.ManagedTransaction) (any, error) {
		queryRes, err := tx.Run(ctx,
			`MATCH (u:User {id: $ownerId})-[:OWNS_GROUP]->(g:Group)
			 OPTIONAL MATCH (m:User)-[:MEMBER_OF]->(g)
			 RETURN g.id AS id, g.name AS name, g.ownerId AS ownerId, g.createdAt AS createdAt, count(m) AS memberCount
			 ORDER BY g.createdAt DESC`,
			map[string]any{"ownerId": ownerID},
		)
		if err != nil {
			return nil, err
		}

		groups := make([]model.Group, 0)
		for queryRes.Next(ctx) {
			rec := queryRes.Record()
			idVal, _ := rec.Get("id")
			nameVal, _ := rec.Get("name")
			ownerVal, _ := rec.Get("ownerId")
			createdVal, _ := rec.Get("createdAt")
			memberCountVal, _ := rec.Get("memberCount")

			createdAt, _ := time.Parse(time.RFC3339, fmt.Sprintf("%v", createdVal))
			var memberCount int64
			if cnt, ok := memberCountVal.(int64); ok {
				memberCount = cnt
			}

			groups = append(groups, model.Group{
				ID:          fmt.Sprintf("%v", idVal),
				Name:        fmt.Sprintf("%v", nameVal),
				OwnerID:     fmt.Sprintf("%v", ownerVal),
				MemberCount: memberCount,
				CreatedAt:   createdAt,
			})
		}
		if err := queryRes.Err(); err != nil {
			return nil, err
		}
		return groups, nil
	})
	if err != nil {
		return nil, err
	}

	return res.([]model.Group), nil
}

// UpsertFolderNode sinhronizuje cvor foldera u Neo4j grafu na osnovu NATS dogadjaja iz files-service-a.
func (r *GroupRepository) UpsertFolderNode(ctx context.Context, folderID, ownerID, name string, parentFolderID *string) error {
	driver, err := r.getDriver()
	if err != nil {
		return err
	}

	session := driver.NewSession(ctx, neo4j.SessionConfig{AccessMode: neo4j.AccessModeWrite})
	defer session.Close(ctx)

	_, err = session.ExecuteWrite(ctx, func(tx neo4j.ManagedTransaction) (any, error) {
		_, err := tx.Run(ctx,
			`MERGE (u:User {id: $ownerId})
			 MERGE (d:Folder {id: $folderId})
			 SET d.name = $name, d.ownerId = $ownerId
			 MERGE (u)-[:OWNS]->(d)`,
			map[string]any{"ownerId": ownerID, "folderId": folderID, "name": name},
		)
		if err != nil {
			return nil, err
		}
		if parentFolderID != nil && *parentFolderID != "" {
			_, err = tx.Run(ctx,
				`MATCH (d:Folder {id: $folderId})
				 MERGE (p:Folder {id: $parentId})
				 MERGE (p)-[:CONTAINS]->(d)`,
				map[string]any{"folderId": folderID, "parentId": *parentFolderID},
			)
		}
		return nil, err
	})
	return err
}

// UpsertFileNode sinhronizuje cvor datoteke u Neo4j grafu na osnovu NATS dogadjaja iz files-service-a.
func (r *GroupRepository) UpsertFileNode(ctx context.Context, fileID, ownerID, name string, folderID *string) error {
	driver, err := r.getDriver()
	if err != nil {
		return err
	}

	session := driver.NewSession(ctx, neo4j.SessionConfig{AccessMode: neo4j.AccessModeWrite})
	defer session.Close(ctx)

	_, err = session.ExecuteWrite(ctx, func(tx neo4j.ManagedTransaction) (any, error) {
		_, err := tx.Run(ctx,
			`MERGE (u:User {id: $ownerId})
			 MERGE (f:File {id: $fileId})
			 SET f.name = $name, f.ownerId = $ownerId
			 MERGE (u)-[:OWNS]->(f)`,
			map[string]any{"ownerId": ownerID, "fileId": fileID, "name": name},
		)
		if err != nil {
			return nil, err
		}
		if folderID != nil && *folderID != "" {
			_, err = tx.Run(ctx,
				`MATCH (f:File {id: $fileId})
				 MERGE (p:Folder {id: $folderId})
				 MERGE (p)-[:CONTAINS]->(f)`,
				map[string]any{"fileId": fileID, "folderId": *folderID},
			)
		}
		return nil, err
	})
	return err
}

func newID() string {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

