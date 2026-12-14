package main

import (
	"log"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/mvxv0/secure-file-storage/common/env"
	"github.com/mvxv0/secure-file-storage/common/events"
	"github.com/mvxv0/secure-file-storage/common/httputil"
	"github.com/mvxv0/secure-file-storage/common/tlsutil"
)

func main() {
	env.Load()
	port := env.GetString("SHARING_SERVICE_PORT", "8083")

	var eventsReceived atomic.Int64

	// Povezivanje na NATS broker i pretplata na dogadjaje iz files-service-a
	eventBus, natsErr := events.Connect("", "sharing-service")
	if natsErr != nil {
		log.Printf("[SHARING-SERVICE] Upozorenje: NATS broker trenutno nije dostupan (%v).", natsErr)
	} else {
		defer eventBus.Close()
		if err := eventBus.QueueSubscribe(events.SubjectAllFiles, "sharing-service", func(evt events.Event) error {
			eventsReceived.Add(1)
			switch evt.Type {
			case events.SubjectFolderCreated, events.SubjectFolderRenamed, events.SubjectFolderDeleted:
				var p events.FolderEventPayload
				if err := evt.DecodePayload(&p); err != nil {
					return err
				}
				log.Printf("[SHARING-SERVICE] [NATS] Primljen dogadjaj '%s' (folderId=%s, name=%s, ownerId=%s) — spreman za azuriranje grafa pristupa",
					evt.Type, p.FolderID, p.Name, p.OwnerID)
			default:
				var p events.FileEventPayload
				if err := evt.DecodePayload(&p); err != nil {
					return err
				}
				log.Printf("[SHARING-SERVICE] [NATS] Primljen dogadjaj '%s' (fileId=%s, name=%s, version=%d, ownerId=%s) — spreman za azuriranje grafa pristupa",
					evt.Type, p.FileID, p.Name, p.Version, p.OwnerID)
			}
			return nil
		}); err != nil {
			log.Printf("[SHARING-SERVICE] Upozorenje: neuspesna pretplata na '%s': %v", events.SubjectAllFiles, err)
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		natsStatus := "disconnected"
		if eventBus.IsConnected() {
			natsStatus = "connected"
		}
		httputil.WriteSuccess(w, http.StatusOK, "sharing-service je aktivan", map[string]interface{}{
			"service":        "sharing-service",
			"nats":           natsStatus,
			"eventsReceived": eventsReceived.Load(),
			"time":           time.Now().Format(time.RFC3339),
		})
	})

	server := &http.Server{
		Addr:         ":" + port,
		Handler:      mux,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 15 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	if err := tlsutil.ListenAndServe(server, "sharing-service", port); err != nil {
		log.Fatalf("[SHARING-SERVICE] Greska pri pokretanju servera: %v", err)
	}
}
