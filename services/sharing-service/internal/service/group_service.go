package service

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/mvxv0/secure-file-storage/services/sharing-service/internal/model"
	"github.com/mvxv0/secure-file-storage/services/sharing-service/internal/repository"
)

var (
	ErrInvalidGroupName = errors.New("naziv grupe mora imati izmedju 2 i 80 karaktera i ne sme sadrzati nedozvoljene znakove (<, >, /, \\)")
)

type GroupService struct {
	repo *repository.GroupRepository
}

func NewGroupService(repo *repository.GroupRepository) *GroupService {
	return &GroupService{repo: repo}
}

// ValidateGroupName proverava naziv grupe (duzina i bezbedni karakteri - zahtev 2.18).
func ValidateGroupName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	length := utf8.RuneCountInString(name)
	if length < 2 || length > 80 || strings.ContainsAny(name, "<>/\\\"'`") {
		return "", ErrInvalidGroupName
	}
	return name, nil
}

// CreateGroup validira ulaz i kreira novu korisnicku grupu u Neo4j graf bazi (zahtev 1.10 / US 04.01).
func (s *GroupService) CreateGroup(ctx context.Context, ownerID, rawName string) (*model.Group, error) {
	name, err := ValidateGroupName(rawName)
	if err != nil {
		return nil, err
	}
	return s.repo.CreateGroup(ctx, ownerID, name)
}

// ListMyGroups vraca sve grupe ciji je vlasnik ulogovani korisnik.
func (s *GroupService) ListMyGroups(ctx context.Context, ownerID string) ([]model.Group, error) {
	return s.repo.FindByOwner(ctx, ownerID)
}

