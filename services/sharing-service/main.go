package main

import (
	"context"
	"log"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mvxv0/secure-file-storage/common/auth"
	"github.com/mvxv0/secure-file-storage/common/events"
	"github.com/mvxv0/secure-file-storage/common/httputil"
	"github.com/mvxv0/secure-file-storage/common/tlsutil"
	"github.com/mvxv0/secure-file-storage/services/sharing-service/internal/config"
	"github.com/mvxv0/secure-file-storage/services/sharing-service/internal/database"
	"github.com/mvxv0/secure-file-storage/services/sharing-service/internal/handler"
	"github.com/mvxv0/secure-file-storage/services/sharing-service/internal/repository"
	"github.com/mvxv0/secure-file-storage/services/sharing-service/internal/service"
)

func main() {
	cfg := config.Load()

	// Inicijalizacija Neo4j repozitorijuma (povezivanje u pozadini dok se Neo4j podize u Dockeru)
	groupRepo := repository.NewGroupRepository(nil)

	var (
		dbMu    sync.RWMutex
		neo4jDB *database.Neo4jDB
	)
	connectNeo4j := func() {
		for {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			db, err := database.Connect(ctx, cfg.Neo4jURI, cfg.Neo4jUser, cfg.Neo4jPassword)
			cancel()
			if err != nil {
				log.Printf("[SHARING-SERVICE] Ceka se Neo4j (%s): %v. Ponovni pokusaj za 5s...", cfg.Neo4jURI, err)
				time.Sleep(5 * time.Second)
				continue
			}
			dbMu.Lock()
			neo4jDB = db
			dbMu.Unlock()
			groupRepo.SetDriver(db.Driver)
			log.Printf("[SHARING-SERVICE] Uspesno povezan na Neo4j graf bazu (%s)", cfg.Neo4jURI)
			return
		}
	}

	go connectNeo4j()
	defer func() {
		dbMu.RLock()
		db := neo4jDB
		dbMu.RUnlock()
		if db != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			db.Close(ctx)
		}
	}()

	var eventsReceived atomic.Int64

	// Povezivanje na NATS broker i pretplata na dogadjaje iz files-service-a (zahtev 2.9 / US 07.01)
	eventBus, natsErr := events.Connect(cfg.NATSURL, "sharing-service")
	if natsErr != nil {
		log.Printf("[SHARING-SERVICE] Upozorenje: NATS broker trenutno nije dostupan (%v).", natsErr)
	} else {
		defer eventBus.Close()
		if err := eventBus.QueueSubscribe(events.SubjectAllFiles, "sharing-service", func(evt events.Event) error {
			eventsReceived.Add(1)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			switch evt.Type {
			case events.SubjectFolderCreated, events.SubjectFolderRenamed:
				var p events.FolderEventPayload
				if err := evt.DecodePayload(&p); err != nil {
					return err
				}
				if err := groupRepo.UpsertFolderNode(ctx, p.FolderID, p.OwnerID, p.Name, p.ParentFolderID); err != nil {
					log.Printf("[SHARING-SERVICE] [NATS] Upozorenje: Neo4j sync foldera '%s' odlozen: %v", p.Name, err)
					return err
				}
				log.Printf("[SHARING-SERVICE] [NATS] Sinhronizovan folder u Neo4j grafu (%s: id=%s, name=%s)", evt.Type, p.FolderID, p.Name)
			case events.SubjectFileUploaded, events.SubjectFileVersionUploaded, events.SubjectFileRenamed:
				var p events.FileEventPayload
				if err := evt.DecodePayload(&p); err != nil {
					return err
				}
				if err := groupRepo.UpsertFileNode(ctx, p.FileID, p.OwnerID, p.Name, p.FolderID); err != nil {
					log.Printf("[SHARING-SERVICE] [NATS] Upozorenje: Neo4j sync datoteke '%s' odlozen: %v", p.Name, err)
					return err
				}
				log.Printf("[SHARING-SERVICE] [NATS] Sinhronizovana datoteka u Neo4j grafu (%s: id=%s, name=%s)", evt.Type, p.FileID, p.Name)
			default:
				log.Printf("[SHARING-SERVICE] [NATS] Primljen dogadjaj '%s' (id=%s)", evt.Type, evt.EventID)
			}
			return nil
		}); err != nil {
			log.Printf("[SHARING-SERVICE] Upozorenje: neuspesna pretplata na '%s': %v", events.SubjectAllFiles, err)
		}
	}

	groupService := service.NewGroupService(groupRepo)
	groupHandler := handler.NewGroupHandler(groupService)

	mux := http.NewServeMux()

	healthHandler := func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()

		dbMu.RLock()
		db := neo4jDB
		dbMu.RUnlock()

		neo4jStatus := "connected"
		if db == nil || db.Ping(ctx) != nil {
			neo4jStatus = "disconnected"
		}

		natsStatus := "disconnected"
		if eventBus.IsConnected() {
			natsStatus = "connected"
		}

		httputil.WriteSuccess(w, http.StatusOK, "sharing-service je aktivan", map[string]interface{}{
			"service":        "sharing-service",
			"neo4j":          neo4jStatus,
			"nats":           natsStatus,
			"eventsReceived": eventsReceived.Load(),
			"time":           time.Now().Format(time.RFC3339),
		})
	}

	mux.HandleFunc("GET /health", healthHandler)
	mux.HandleFunc("GET /api/sharing/health", healthHandler)

	// Rute za upravljanje grupama korisnika (zahtev 1.10 / US 04.01)
	rkOrAdmin := []string{"RK", "A"}
	mux.HandleFunc("POST /api/groups", auth.RequireRoles(cfg.JWTSecret, rkOrAdmin, groupHandler.CreateGroup))
	mux.HandleFunc("GET /api/groups", auth.RequireRoles(cfg.JWTSecret, rkOrAdmin, groupHandler.ListMyGroups))

	responseTimeout := httputil.LoadResponseTimeout("SHARING_SERVICE_RESPONSE_TIMEOUT_MS", 8000)

	server := &http.Server{
		Addr:         ":" + cfg.Port,
		Handler:      httputil.ResponseTimeoutMiddleware(responseTimeout, mux),
		ReadTimeout:  15 * time.Second,
		WriteTimeout: responseTimeout + 5*time.Second,
		IdleTimeout:  60 * time.Second,
	}

	if err := tlsutil.ListenAndServe(server, "sharing-service", cfg.Port); err != nil {
		log.Fatalf("[SHARING-SERVICE] Greska pri pokretanju servera: %v", err)
	}
}
