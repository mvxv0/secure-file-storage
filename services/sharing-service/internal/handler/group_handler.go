package handler

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/mvxv0/secure-file-storage/common/auth"
	"github.com/mvxv0/secure-file-storage/common/httputil"
	"github.com/mvxv0/secure-file-storage/services/sharing-service/internal/repository"
	"github.com/mvxv0/secure-file-storage/services/sharing-service/internal/service"
)

type GroupHandler struct {
	groupService *service.GroupService
}

func NewGroupHandler(groupService *service.GroupService) *GroupHandler {
	return &GroupHandler{groupService: groupService}
}

type createGroupRequest struct {
	Name string `json:"name"`
}

// CreateGroup obradjuje POST /api/groups (zahtev 1.10 / US 04.01).
func (h *GroupHandler) CreateGroup(w http.ResponseWriter, r *http.Request) {
	claims, ok := auth.GetClaims(r)
	if !ok {
		httputil.WriteError(w, http.StatusUnauthorized, "Korisnik nije autentifikovan")
		return
	}

	var req createGroupRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Nevalidan JSON format zahteva")
		return
	}

	group, err := h.groupService.CreateGroup(r.Context(), claims.UserID, req.Name)
	if err != nil {
		h.writeGroupError(w, err)
		return
	}

	httputil.WriteSuccess(w, http.StatusCreated, "Grupa korisnika je uspesno kreirana", group)
}

// ListMyGroups obradjuje GET /api/groups (vraca grupe ulogovanog korisnika).
func (h *GroupHandler) ListMyGroups(w http.ResponseWriter, r *http.Request) {
	claims, ok := auth.GetClaims(r)
	if !ok {
		httputil.WriteError(w, http.StatusUnauthorized, "Korisnik nije autentifikovan")
		return
	}

	groups, err := h.groupService.ListMyGroups(r.Context(), claims.UserID)
	if err != nil {
		h.writeGroupError(w, err)
		return
	}

	httputil.WriteSuccess(w, http.StatusOK, "Lista grupa uspesno dobavljena", groups)
}

func (h *GroupHandler) writeGroupError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, service.ErrInvalidGroupName):
		httputil.WriteError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, repository.ErrGroupAlreadyExists):
		httputil.WriteError(w, http.StatusConflict, err.Error())
	case errors.Is(err, repository.ErrGroupNotFound):
		httputil.WriteError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, repository.ErrDatabaseNotConnected):
		httputil.WriteFallback(w, http.StatusServiceUnavailable, "neo4j",
			"Graf baza za deljenje (Neo4j) trenutno nije dostupna. Ostale funkcionalnosti sistema nastavljaju da rade normalno.",
			map[string]interface{}{"reason": "database_unavailable"})
	default:
		httputil.WriteError(w, http.StatusInternalServerError, "Greska u servisu za deljenje: "+err.Error())
	}
}
