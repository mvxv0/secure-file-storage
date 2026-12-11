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
	port := env.GetString("ANALYTICS_SERVICE_PORT", "8085")

	var eventsReceived atomic.Int64

	// Povezivanje na NATS broker i pretplata na dogadjaje aktivnosti (spremno za zahtev 1.14 / 1.15)
	eventBus, natsErr := events.Connect("", "analytics-service")
	if natsErr != nil {
		log.Printf("[ANALYTICS-SERVICE] Upozorenje: NATS broker trenutno nije dostupan (%v).", natsErr)
	} else {
		defer eventBus.Close()
		onEvent := func(evt events.Event) error {
			eventsReceived.Add(1)
			log.Printf("[ANALYTICS-SERVICE] [NATS] Primljen dogadjaj '%s' (id=%s, source=%s)", evt.Type, evt.EventID, evt.Source)
			return nil
		}
		_ = eventBus.QueueSubscribe(events.SubjectAllFiles, "analytics-service", onEvent)
		_ = eventBus.QueueSubscribe(events.SubjectAllSharing, "analytics-service", onEvent)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		natsStatus := "disconnected"
		if eventBus.IsConnected() {
			natsStatus = "connected"
		}
		httputil.WriteSuccess(w, http.StatusOK, "analytics-service je aktivan", map[string]interface{}{
			"service":        "analytics-service",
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

	if err := tlsutil.ListenAndServe(server, "analytics-service", port); err != nil {
		log.Fatalf("[ANALYTICS-SERVICE] Greska pri pokretanju servera: %v", err)
	}
}
