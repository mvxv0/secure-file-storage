package events

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/mvxv0/secure-file-storage/common/env"
	"github.com/nats-io/nats.go"
)

const (
	DefaultNATSURL  = "nats://localhost:4222"
	EventStreamName = "GDRIVE_EVENTS"
)

// EventBus predstavlja zajednicki klijent za asinhronu Pub/Sub komunikaciju preko NATS-a (sa JetStream podrskom).
type EventBus struct {
	conn        *nats.Conn
	js          nats.JetStreamContext
	serviceName string
	jetStreamOn bool
}

// Connect uspostavlja vezu sa NATS brokerom i inicijalizuje JetStream stream za at-least-once isporuku poruka.
func Connect(natsURL, serviceName string) (*EventBus, error) {
	url := strings.TrimSpace(natsURL)
	if url == "" {
		url = env.GetString("NATS_URL", DefaultNATSURL)
	}

	opts := []nats.Option{
		nats.Name(serviceName),
		nats.Timeout(5 * time.Second),
		nats.MaxReconnects(-1),
		nats.ReconnectWait(2 * time.Second),
		nats.DisconnectErrHandler(func(_ *nats.Conn, err error) {
			if err != nil {
				log.Printf("[NATS] [%s] Prekinuta veza sa brokerom: %v", serviceName, err)
			}
		}),
		nats.ReconnectHandler(func(nc *nats.Conn) {
			log.Printf("[NATS] [%s] Ponovo povezan na broker (%s)", serviceName, nc.ConnectedUrl())
		}),
	}

	conn, err := nats.Connect(url, opts...)
	if err != nil {
		return nil, fmt.Errorf("neuspesno povezivanje na NATS (%s): %w", url, err)
	}

	bus := &EventBus{
		conn:        conn,
		serviceName: serviceName,
	}

	// Pokusaj inicijalizacije NATS JetStream-a (at-least-once garancija isporuke)
	if js, err := conn.JetStream(); err == nil {
		if streamErr := ensureEventStream(js); streamErr != nil {
			log.Printf("[NATS] [%s] Upozorenje: JetStream stream nije inicijalizovan (%v), koristi se Core NATS", serviceName, streamErr)
		} else {
			bus.js = js
			bus.jetStreamOn = true
		}
	}

	mode := "Core NATS"
	if bus.jetStreamOn {
		mode = "JetStream (at-least-once)"
	}
	log.Printf("[NATS] [%s] Uspesno povezan na %s [rezim: %s]", serviceName, conn.ConnectedUrl(), mode)

	return bus, nil
}

// ensureEventStream kreira zajednicki JetStream stream GDRIVE_EVENTS ukoliko vec ne postoji.
func ensureEventStream(js nats.JetStreamContext) error {
	if _, err := js.StreamInfo(EventStreamName); err == nil {
		return nil
	} else if !errors.Is(err, nats.ErrStreamNotFound) {
		return err
	}

	_, err := js.AddStream(&nats.StreamConfig{
		Name:      EventStreamName,
		Subjects:  []string{SubjectAllFiles, SubjectAllSharing, SubjectAllUsers},
		Retention: nats.LimitsPolicy,
		MaxAge:    24 * time.Hour,
		Storage:   nats.FileStorage,
	})
	if err != nil && !strings.Contains(strings.ToLower(err.Error()), "already in use") {
		return err
	}
	return nil
}

// Publish asinhrono objavljuje dogadjaj na zadatu NATS temu (fire-and-forget, ne blokira na odgovor drugog servisa).
func (b *EventBus) Publish(subject string, payload interface{}) error {
	if b == nil || b.conn == nil || !b.conn.IsConnected() {
		return errors.New("NATS broker trenutno nije povezan")
	}

	rawPayload, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("greska pri serijalizaciji payload-a za '%s': %w", subject, err)
	}

	evt := Event{
		EventID:   newEventID(),
		Type:      subject,
		Source:    b.serviceName,
		Timestamp: time.Now().UTC(),
		Payload:   rawPayload,
	}

	data, err := json.Marshal(evt)
	if err != nil {
		return fmt.Errorf("greska pri serijalizaciji dogadjaja '%s': %w", subject, err)
	}

	if b.jetStreamOn && b.js != nil {
		if _, err := b.js.Publish(subject, data); err != nil {
			return fmt.Errorf("greska pri JetStream objavljivanju na '%s': %w", subject, err)
		}
	} else {
		if err := b.conn.Publish(subject, data); err != nil {
			return fmt.Errorf("greska pri objavljivanju na '%s': %w", subject, err)
		}
	}

	log.Printf("[NATS] [%s] Objavljen dogadjaj '%s' (id=%s)", b.serviceName, subject, evt.EventID)
	return nil
}

// QueueSubscribe prijavljuje servis na NATS temu unutar zadate queue grupe.
// Svaka poruka se isporucuje svim razlicitim queue grupama (Pub/Sub), ali samo jednoj instanci unutar iste grupe.
func (b *EventBus) QueueSubscribe(subject, queueGroup string, handler func(Event) error) error {
	if b == nil || b.conn == nil {
		return errors.New("NATS broker nije inicijalizovan")
	}

	callback := func(msg *nats.Msg) {
		var evt Event
		if err := json.Unmarshal(msg.Data, &evt); err != nil {
			log.Printf("[NATS] [%s] Nevalidan format poruke na temi '%s': %v", b.serviceName, msg.Subject, err)
			if b.jetStreamOn {
				_ = msg.Term()
			}
			return
		}

		if err := handler(evt); err != nil {
			log.Printf("[NATS] [%s] Greska pri obradi dogadjaja '%s' (id=%s): %v", b.serviceName, evt.Type, evt.EventID, err)
			if b.jetStreamOn {
				_ = msg.Nak()
			}
			return
		}

		if b.jetStreamOn {
			_ = msg.Ack()
		}
	}

	if b.jetStreamOn && b.js != nil {
		durableName := sanitizeDurableName(queueGroup + "_" + subject)
		_, err := b.js.QueueSubscribe(
			subject,
			queueGroup,
			callback,
			nats.Durable(durableName),
			nats.ManualAck(),
			nats.DeliverAll(),
			nats.AckWait(15*time.Second),
		)
		if err == nil {
			log.Printf("[NATS] [%s] Pretplacen (JetStream Queue='%s', durable='%s') na temu '%s'",
				b.serviceName, queueGroup, durableName, subject)
			return nil
		}
		log.Printf("[NATS] [%s] Upozorenje: JetStream QueueSubscribe nije uspeo za '%s' (%v), prelazim na Core NATS",
			b.serviceName, subject, err)
	}

	if _, err := b.conn.QueueSubscribe(subject, queueGroup, callback); err != nil {
		return fmt.Errorf("greska pri pretplati na '%s': %w", subject, err)
	}

	log.Printf("[NATS] [%s] Pretplacen (Core Queue='%s') na temu '%s'", b.serviceName, queueGroup, subject)
	return nil
}

// IsConnected vraca true ako je aktivna veza sa NATS serverom.
func (b *EventBus) IsConnected() bool {
	return b != nil && b.conn != nil && b.conn.IsConnected()
}

// Close zatvara konekciju ka NATS brokeru.
func (b *EventBus) Close() {
	if b != nil && b.conn != nil {
		b.conn.Drain()
		b.conn.Close()
	}
}

func sanitizeDurableName(raw string) string {
	replacer := strings.NewReplacer(".", "_", ">", "all", "*", "any", "-", "_")
	return replacer.Replace(raw)
}

