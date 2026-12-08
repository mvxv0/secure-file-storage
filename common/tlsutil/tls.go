package tlsutil

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/mvxv0/secure-file-storage/common/env"
)

// IsInternalTLSEnabled proverava da li je ukljucen HTTPS za internu komunikaciju izmedju mikroservisa.
func IsInternalTLSEnabled() bool {
	val := strings.ToLower(strings.TrimSpace(env.GetString("INTERNAL_TLS_ENABLED", "false")))
	return val == "true" || val == "1" || val == "yes"
}

// LoadServerTLSConfig ucitava X.509 sertifikat i privatni kljuc za HTTPS server mikroservisa (TLS >= 1.2).
func LoadServerTLSConfig(certFile, keyFile string) (*tls.Config, error) {
	pair, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("neuspesno ucitavanje TLS sertifikata (%s, %s): %w", certFile, keyFile, err)
	}

	return &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{pair},
	}, nil
}

// LoadClientTLSConfig ucitava interni CA sertifikat u RootCAs kako bi HTTP klijent kriptografski
// verifikovao sertifikate drugih mikroservisa bez gasenja provere (bez InsecureSkipVerify).
func LoadClientTLSConfig(caCertFile string) (*tls.Config, error) {
	caCertFile = strings.TrimSpace(caCertFile)
	if caCertFile == "" {
		return nil, nil
	}

	caPEM, err := os.ReadFile(caCertFile)
	if err != nil {
		return nil, fmt.Errorf("neuspesno citanje CA sertifikata '%s': %w", caCertFile, err)
	}

	rootCAs, err := x509.SystemCertPool()
	if err != nil || rootCAs == nil {
		rootCAs = x509.NewCertPool()
	}

	if ok := rootCAs.AppendCertsFromPEM(caPEM); !ok {
		return nil, fmt.Errorf("CA fajl '%s' ne sadrzi validan PEM sertifikat", caCertFile)
	}

	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		RootCAs:    rootCAs,
	}, nil
}

// ListenAndServe pokrece HTTP ili HTTPS server mikroservisa u zavisnosti od INTERNAL_TLS_ENABLED konfiguracije.
func ListenAndServe(server *http.Server, serviceName string, port string) error {
	tag := strings.ToUpper(serviceName)

	if IsInternalTLSEnabled() {
		certFile := env.GetString("INTERNAL_TLS_CERT_FILE", filepath.Join("certs", serviceName+".crt"))
		keyFile := env.GetString("INTERNAL_TLS_KEY_FILE", filepath.Join("certs", serviceName+".key"))

		tlsCfg, err := LoadServerTLSConfig(certFile, keyFile)
		if err != nil {
			return fmt.Errorf("[%s] greska pri konfigurisanju internog HTTPS-a: %w", tag, err)
		}
		server.TLSConfig = tlsCfg

		log.Printf("[%s] Pokrenut preko HTTPS-a na https://localhost:%s (TLS >= 1.2, cert: %s)", tag, port, certFile)
		return server.ListenAndServeTLS("", "")
	}

	log.Printf("[%s] Pokrenut na http://localhost:%s", tag, port)
	return server.ListenAndServe()
}
