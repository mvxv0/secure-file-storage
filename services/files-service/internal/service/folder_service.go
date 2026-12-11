package service

import (
	"context"
	"errors"
	"log"
	"strings"

	"github.com/mvxv0/secure-file-storage/common/events"
	"github.com/mvxv0/secure-file-storage/services/files-service/internal/model"
	"github.com/mvxv0/secure-file-storage/services/files-service/internal/repository"
)

var (
	ErrInvalidFolderName = errors.New("naziv foldera mora imati izmedju 1 i 100 karaktera i ne sme sadrzati znakove: /, \\")
	ErrParentNotOwned    = errors.New("nemate pravo pristupa zadatom roditeljskom folderu")
)

type FolderService struct {
	repo     *repository.FolderRepository
	eventBus *events.EventBus
}

func NewFolderService(repo *repository.FolderRepository) *FolderService {
	return &FolderService{repo: repo}
}

func (s *FolderService) SetEventBus(bus *events.EventBus) {
	s.eventBus = bus
}

func (s *FolderService) publishFolderEvent(subject string, payload events.FolderEventPayload) {
	if s.eventBus == nil {
		return
	}
	if err := s.eventBus.Publish(subject, payload); err != nil {
		log.Printf("[FILES-SERVICE] Upozorenje: neuspesno objavljivanje NATS dogadjaja '%s': %v", subject, err)
	}
}

type CreateFolderInput struct {
	Name           string  `json:"name"`
	ParentFolderID *string `json:"parentFolderId,omitempty"` // nil za korenski folder
}

// CreateFolder kreira novi folder u korenskom folderu ili u nekom podfolderu (zahtev 1.4):
// - podrzava hijerarhiju proizvoljne dubine (parent-reference šablon)
// - vrsi proveru i validaciju naziva foldera (sprecavanje nevalidnih karaktera)
// - ako je naveden roditelj, proverava njegovo postojanje i vlasnistvo
// - sprecava duplirana imena foldera na istom nivou
func (s *FolderService) CreateFolder(ctx context.Context, ownerID string, input CreateFolderInput) (*model.Folder, error) {
	name := strings.TrimSpace(input.Name)

	// validacija naziva foldera (zahtev 2.18 input validation)
	if name == "" || len(name) > 100 || strings.ContainsAny(name, "/\\") || name == "." || name == ".." {
		return nil, ErrInvalidFolderName
	}

	var parentID *string
	if input.ParentFolderID != nil && strings.TrimSpace(*input.ParentFolderID) != "" {
		cleaned := strings.TrimSpace(*input.ParentFolderID)
		parentID = &cleaned

		// provera da li roditeljski folder postoji
		parent, err := s.repo.FindByID(ctx, *parentID)
		if err != nil {
			return nil, err
		}

		// provera da li je trenutno ulogovani korisnik vlasnik roditeljskog foldera
		if parent.OwnerID != ownerID {
			return nil, ErrParentNotOwned
		}
	}

	// provera da li folder sa istim nazivom vec postoji u ovom roditeljskom folderu (ili u root-u)
	existing, err := s.repo.FindByNameAndParent(ctx, ownerID, parentID, name)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return nil, repository.ErrFolderAlreadyExists
	}

	folder := &model.Folder{
		Name:           name,
		OwnerID:        ownerID,
		ParentFolderID: parentID,
	}

	if err := s.repo.Create(ctx, folder); err != nil {
		return nil, err
	}

	// Asinhrono obavestavanje ostalih servisa o kreiranju foldera (zahtev 2.9 / US 07.01)
	s.publishFolderEvent(events.SubjectFolderCreated, events.FolderEventPayload{
		FolderID:       folder.ID,
		OwnerID:        folder.OwnerID,
		ParentFolderID: folder.ParentFolderID,
		Name:           folder.Name,
	})

	return folder, nil
}

// GetFolderContents vraca podfoldere unutar foldera (ili u root-u ako je folderID == nil)
func (s *FolderService) GetFolderContents(ctx context.Context, ownerID string, folderID *string) ([]model.Folder, error) {
	if folderID != nil {
		// provera da li folder postoji i da li pripada korisniku
		currentFolder, err := s.repo.FindByID(ctx, *folderID)
		if err != nil {
			return nil, err
		}
		if currentFolder.OwnerID != ownerID {
			return nil, ErrParentNotOwned
		}
	}

	return s.repo.FindSubfolders(ctx, ownerID, folderID)
}

// GetFolderDetails vraca detalje o jednom folderu
func (s *FolderService) GetFolderDetails(ctx context.Context, ownerID, folderID string) (*model.Folder, error) {
	folder, err := s.repo.FindByID(ctx, folderID)
	if err != nil {
		return nil, err
	}
	if folder.OwnerID != ownerID {
		return nil, ErrParentNotOwned
	}
	return folder, nil
}

// ValidateFolderName proverava naziv foldera (duzina, nedozvoljeni karakteri, path traversal)
func ValidateFolderName(rawName string) (string, error) {
	name := strings.TrimSpace(rawName)
	if name == "" || len(name) > 100 || strings.ContainsAny(name, "/\\<>:\"|?*") || name == "." || name == ".." {
		return "", ErrInvalidFolderName
	}
	return name, nil
}

// RenameFolder menja naziv postojeceg foldera uz proveru vlasnistva, validaciju i sprecavanje duplikata (zahtev 1.6)
func (s *FolderService) RenameFolder(ctx context.Context, ownerID, folderID, newName string) (*model.Folder, error) {
	cleanName, err := ValidateFolderName(newName)
	if err != nil {
		return nil, err
	}

	folder, err := s.repo.FindByID(ctx, folderID)
	if err != nil {
		return nil, err
	}
	if folder.OwnerID != ownerID {
		return nil, ErrParentNotOwned
	}

	if folder.Name == cleanName {
		return folder, nil
	}

	existing, err := s.repo.FindByNameAndParent(ctx, ownerID, folder.ParentFolderID, cleanName)
	if err != nil {
		return nil, err
	}
	if existing != nil && existing.ID != folder.ID {
		return nil, repository.ErrFolderAlreadyExists
	}

	oldName := folder.Name
	updated, err := s.repo.Rename(ctx, folderID, cleanName)
	if err != nil {
		return nil, err
	}

	// Asinhrono obavestavanje ostalih servisa o preimenovanju foldera
	s.publishFolderEvent(events.SubjectFolderRenamed, events.FolderEventPayload{
		FolderID:       updated.ID,
		OwnerID:        updated.OwnerID,
		ParentFolderID: updated.ParentFolderID,
		Name:           updated.Name,
		OldName:        oldName,
	})

	return updated, nil
}
