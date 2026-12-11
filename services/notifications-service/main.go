package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/mvxv0/secure-file-storage/common/auth"
	"github.com/mvxv0/secure-file-storage/common/events"
	"github.com/mvxv0/secure-file-storage/common/httputil"
	"github.com/mvxv0/secure-file-storage/common/tlsutil"
	"github.com/mvxv0/secure-file-storage/services/notifications-service/internal/config"
	"github.com/mvxv0/secure-file-storage/services/notifications-service/internal/database"
	"github.com/mvxv0/secure-file-storage/services/notifications-service/internal/handler"
	"github.com/mvxv0/secure-file-storage/services/notifications-service/internal/repository"
	"github.com/mvxv0/secure-file-storage/services/notifications-service/internal/service"
)

func main() {
	cfg := config.Load()

	// inicijalizacija repozitorijuma (povezuje se na Cassandru cim klaster postane dostupan)
	notificationRepo := repository.NewNotificationRepository(nil)

	var (
		dbMu        sync.RWMutex
		cassandraDB *database.CassandraDB
	)
	connectCassandra := func() {
		for {
			db, err := database.Connect(cfg.CassandraHosts, cfg.CassandraKeyspace)
			if err != nil {
				log.Printf("[NOTIFICATIONS-SERVICE] Ceka se Cassandra (%s): %v. Ponovni pokusaj za 5s...", cfg.CassandraHosts, err)
				time.Sleep(5 * time.Second)
				continue
			}
			dbMu.Lock()
			cassandraDB = db
			dbMu.Unlock()
			notificationRepo.SetSession(db.Session)
			log.Printf("[NOTIFICATIONS-SERVICE] Uspesno povezan na Cassandra klaster (%s)", cfg.CassandraHosts)
			return
		}
	}

	// pokrecemo povezivanje u pozadini kako servis ne bi pao dok se Cassandra podize u Dockeru
	go connectCassandra()
	defer func() {
		dbMu.RLock()
		db := cassandraDB
		dbMu.RUnlock()
		if db != nil {
			db.Close()
		}
	}()

	notificationService := service.NewNotificationService(notificationRepo, cfg.AutoSeed)
	notificationHandler := handler.NewNotificationHandler(notificationService)

	// Povezivanje na NATS broker i asinhrona pretplata na dogadjaje
	eventBus, natsErr := events.Connect("", "notifications-service")
	if natsErr != nil {
		log.Printf("[NOTIFICATIONS-SERVICE] Upozorenje: NATS broker trenutno nije dostupan (%v).", natsErr)
	} else {
		defer eventBus.Close()

		// 1. Reakcija na odobrenje/odbijanje kvote iz users-service -> automatski upis notifikacije u Cassandru
		_ = eventBus.QueueSubscribe(events.SubjectAllUsers, "notifications-service", func(evt events.Event) error {
			var p events.QuotaEventPayload
			if err := evt.DecodePayload(&p); err != nil {
				return err
			}
			notifType := "QUOTA_UPDATED"
			msg := fmt.Sprintf("Vas zahtev za povecanje kvote je obradjen (status: %s).", p.Status)
			if evt.Type == events.SubjectQuotaApproved {
				notifType = "QUOTA_APPROVED"
				msg = fmt.Sprintf("Administrator je odobrio vas zahtev za povecanje kvote na %d MB.", p.RequestedQuota/(1024*1024))
			} else if evt.Type == events.SubjectQuotaRejected {
				notifType = "QUOTA_REJECTED"
				msg = "Administrator je odbio vas zahtev za povecanje kvote skladista."
			}

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := notificationService.CreateNotification(ctx, service.CreateNotificationInput{
				UserID:       p.UserID,
				Type:         notifType,
				ResourceID:   p.RequestID,
				ResourceName: "Storage Quota",
				Message:      msg,
			}); err != nil {
				return err
			}
			log.Printf("[NOTIFICATIONS-SERVICE] [NATS] Sacuvana notifikacija '%s' u Cassandri za korisnika %s", notifType, p.UserID)
			return nil
		})

		// 2. Pretplata na files.> i sharing.> dogadjaje (spremna osnova za US 07.02 / zahtev 1.12)
		_ = eventBus.QueueSubscribe(events.SubjectAllFiles, "notifications-service", func(evt events.Event) error {
			log.Printf("[NOTIFICATIONS-SERVICE] [NATS] Primljen dogadjaj '%s' (id=%s, source=%s)", evt.Type, evt.EventID, evt.Source)
			return nil
		})
		_ = eventBus.QueueSubscribe(events.SubjectAllSharing, "notifications-service", func(evt events.Event) error {
			log.Printf("[NOTIFICATIONS-SERVICE] [NATS] Primljen dogadjaj '%s' (id=%s, source=%s)", evt.Type, evt.EventID, evt.Source)
			return nil
		})
	}

	mux := http.NewServeMux()

	healthHandler := func(w http.ResponseWriter, r *http.Request) {
		dbMu.RLock()
		db := cassandraDB
		dbMu.RUnlock()

		cassandraStatus := "connected"
		if db == nil || db.Ping() != nil {
			cassandraStatus = "disconnected"
		}

		natsStatus := "disconnected"
		if eventBus.IsConnected() {
			natsStatus = "connected"
		}

		httputil.WriteSuccess(w, http.StatusOK, "notifications-service je aktivan", map[string]string{
			"service":   "notifications-service",
			"cassandra": cassandraStatus,
			"nats":      natsStatus,
			"keyspace":  cfg.CassandraKeyspace,
			"time":      time.Now().Format(time.RFC3339),
		})
	}

	mux.HandleFunc("GET /health", healthHandler)
	mux.HandleFunc("GET /api/notifications/health", healthHandler)

	// rute za pregled i rucno popunjavanje notifikacija uz kontrolu pristupa po ulozi ([US 09.01])
	rkOrAdmin := []string{"RK", "A"}
	mux.HandleFunc("GET /api/notifications", auth.RequireRoles(cfg.JWTSecret, rkOrAdmin, notificationHandler.GetNotifications))
	mux.HandleFunc("POST /api/notifications", auth.RequireRoles(cfg.JWTSecret, rkOrAdmin, notificationHandler.CreateNotification))
	mux.HandleFunc("POST /api/notifications/seed", auth.RequireRoles(cfg.JWTSecret, rkOrAdmin, notificationHandler.SeedNotifications))
	mux.HandleFunc("POST /api/notifications/read", auth.RequireRoles(cfg.JWTSecret, rkOrAdmin, notificationHandler.MarkAllAsRead))

	// eksplicitan timeout za vracanje odgovora korisniku (zahtev 2.6.6 / US 07.05)
	responseTimeout := httputil.LoadResponseTimeout("NOTIFICATIONS_SERVICE_RESPONSE_TIMEOUT_MS", 8000)

	server := &http.Server{
		Addr:         ":" + cfg.Port,
		Handler:      httputil.ResponseTimeoutMiddleware(responseTimeout, mux),
		ReadTimeout:  15 * time.Second,
		WriteTimeout: responseTimeout + 5*time.Second,
		IdleTimeout:  60 * time.Second,
	}

	if err := tlsutil.ListenAndServe(server, "notifications-service", cfg.Port); err != nil {
		log.Fatalf("[NOTIFICATIONS-SERVICE] Greska pri pokretanju servera: %v", err)
	}
}
