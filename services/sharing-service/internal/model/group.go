package model

import "time"

// Group predstavlja korisnicku grupu u Neo4j graf bazi (zahtev 1.10 / US 04.01).
// U grafu: (:User {id: ownerId})-[:OWNS_GROUP]->(:Group {id, name, ownerId, createdAt})
type Group struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	OwnerID     string    `json:"ownerId"`
	MemberCount int64     `json:"memberCount"`
	CreatedAt   time.Time `json:"createdAt"`
}

