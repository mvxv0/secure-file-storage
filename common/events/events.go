package events

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"time"
)

// NATS teme (subjects) za asinhronu komunikaciju izmedju mikroservisa
const (
	// Dogadjaji koje emituje files-service
	SubjectFileUploaded        = "files.file.uploaded"
	SubjectFileVersionUploaded = "files.file.version_uploaded"
	SubjectFileRenamed         = "files.file.renamed"
	SubjectFileDeleted         = "files.file.deleted"
	SubjectFolderCreated       = "files.folder.created"
	SubjectFolderRenamed       = "files.folder.renamed"
	SubjectFolderDeleted       = "files.folder.deleted"

	// Dogadjaji koje emituje sharing-service (spremno za zahtev 1.10 / 1.12)
	SubjectContentShared   = "sharing.content.shared"
	SubjectContentUnshared = "sharing.content.unshared"

	// Dogadjaji koje emituje users-service
	SubjectQuotaApproved = "users.quota.approved"
	SubjectQuotaRejected = "users.quota.rejected"

	// Wildcard teme za pretplatu
	SubjectAllFiles   = "files.>"
	SubjectAllSharing = "sharing.>"
	SubjectAllUsers   = "users.>"
)

// Event predstavlja standardni format (envelope) asinhrone poruke koja se razmenjuje preko NATS-a.
type Event struct {
	EventID   string          `json:"eventId"`
	Type      string          `json:"type"`
	Source    string          `json:"source"`
	Timestamp time.Time       `json:"timestamp"`
	Payload   json.RawMessage `json:"payload"`
}

// DecodePayload deserijalizuje payload polje dogadjaja u ciljanu Go strukturu.
func (e Event) DecodePayload(target interface{}) error {
	return json.Unmarshal(e.Payload, target)
}

// FileEventPayload sadrzi sve potrebne podatke o datoteci kako bi drugi servisi mogli da ga obrade bez dodatnih sinhronih poziva.
type FileEventPayload struct {
	FileID     string  `json:"fileId"`
	OwnerID    string  `json:"ownerId"`
	FolderID   *string `json:"folderId,omitempty"`
	Name       string  `json:"name"`
	OldName    string  `json:"oldName,omitempty"`
	MimeType   string  `json:"mimeType,omitempty"`
	Size       int64   `json:"size,omitempty"`
	Version    int     `json:"version,omitempty"`
	ContentRef string  `json:"contentRef,omitempty"`
	Checksum   string  `json:"checksum,omitempty"`
}

// FolderEventPayload sadrzi podatke o folderu za sinhronizaciju grafa pristupa i pracenje aktivnosti.
type FolderEventPayload struct {
	FolderID       string  `json:"folderId"`
	OwnerID        string  `json:"ownerId"`
	ParentFolderID *string `json:"parentFolderId,omitempty"`
	Name           string  `json:"name"`
	OldName        string  `json:"oldName,omitempty"`
}

// SharingEventPayload sadrzi podatke o deljenju datoteke ili foldera (koriste sharing-service i notifications-service).
type SharingEventPayload struct {
	ResourceID    string `json:"resourceId"`
	ResourceType  string `json:"resourceType"` // "file" ili "folder"
	ResourceName  string `json:"resourceName"`
	OwnerID       string `json:"ownerId"`
	TargetUserID  string `json:"targetUserId,omitempty"`
	TargetGroupID string `json:"targetGroupId,omitempty"`
}

// QuotaEventPayload sadrzi podatke o odobrenju ili odbijanju zahteva za povecanje kvote skladista.
type QuotaEventPayload struct {
	RequestID      string `json:"requestId"`
	UserID         string `json:"userId"`
	UserEmail      string `json:"userEmail"`
	AdminID        string `json:"adminId"`
	CurrentQuota   int64  `json:"currentQuota"`
	RequestedQuota int64  `json:"requestedQuota"`
	Status         string `json:"status"`
}

func newEventID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return time.Now().UTC().Format("20060102150405.000000000")
	}
	return hex.EncodeToString(b)
}
