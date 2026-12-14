package main

import (
	"context"
	"log"
	"net/http"
	"time"

	"github.com/mvxv0/secure-file-storage/common/auth"
	"github.com/mvxv0/secure-file-storage/common/circuitbreaker"
	"github.com/mvxv0/secure-file-storage/common/events"
	"github.com/mvxv0/secure-file-storage/common/httpclient"
	"github.com/mvxv0/secure-file-storage/common/httputil"
	"github.com/mvxv0/secure-file-storage/common/tlsutil"
	"github.com/mvxv0/secure-file-storage/services/files-service/internal/client"
	"github.com/mvxv0/secure-file-storage/services/files-service/internal/config"
	"github.com/mvxv0/secure-file-storage/services/files-service/internal/database"
	"github.com/mvxv0/secure-file-storage/services/files-service/internal/handler"
	"github.com/mvxv0/secure-file-storage/services/files-service/internal/repository"
	"github.com/mvxv0/secure-file-storage/services/files-service/internal/service"
	"github.com/mvxv0/secure-file-storage/services/files-service/internal/storage"
)

func main() {
	cfg := config.Load()

	// povezivanje na MongoDB bazu (files_db na portu 27017)
	mongoDB, err := database.Connect(cfg.MongoURI, cfg.MongoDBName)
	if err != nil {
		log.Printf("[FILES-SERVICE] Upozorenje: MongoDB trenutno nije dostupan (%v). Pokrenite 'docker compose up -d'", err)
	} else {
		log.Printf("[FILES-SERVICE] Uspesno povezan na MongoDB bazu '%s'", cfg.MongoDBName)
		defer func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = mongoDB.Disconnect(ctx)
		}()
	}

	// inicijalizacija object store-a za binarni sadrzaj datoteka (MinIO po podrazumevanoj konfiguraciji
	var fileStore storage.ObjectStore
	storageType := cfg.StorageBackend
	if storageType == "local" {
		fileStore = storage.NewLocalStore(cfg.StorageDir)
		log.Printf("[FILES-SERVICE] Koristi se lokalno skladiste (%s)", cfg.StorageDir)
	} else {
		storageType = "minio"
		initCtx, cancel := context.WithTimeout(context.Background(), cfg.HTTPClient.Timeout)
		minioStore, minioErr := storage.NewMinioStore(initCtx, storage.MinioConfig{
			Endpoint:  cfg.MinioEndpoint,
			AccessKey: cfg.MinioAccessKey,
			SecretKey: cfg.MinioSecretKey,
			Bucket:    cfg.MinioBucket,
			UseSSL:    cfg.MinioUseSSL,
		}, httpclient.NewTransport(cfg.HTTPClient))
		cancel()

		if minioErr != nil {
			log.Printf("[FILES-SERVICE] Upozorenje pri inicijalizaciji MinIO object store-a (%v). Bucket ce biti proveren pri prvom zahtevu.", minioErr)
		} else {
			log.Printf("[FILES-SERVICE] Uspesno povezan na MinIO object store (%s, bucket: '%s')", cfg.MinioEndpoint, cfg.MinioBucket)
		}
		if minioStore != nil {
			fileStore = minioStore
		} else {
			storageType = "local"
			fileStore = storage.NewLocalStore(cfg.StorageDir)
		}
	}

	if mongoDB == nil {
		mongoDB = &database.MongoDB{}
	}

	folderRepo := repository.NewFolderRepository(mongoDB.DB)
	fileRepo := repository.NewFileRepository(mongoDB.DB)

	usersCB := circuitbreaker.New("users-service", circuitbreaker.LoadConfigFromEnv())
	usersClient := client.NewFallbackQuotaClient(client.NewHTTPUsersClient(cfg.UsersServiceURL, cfg.HTTPClient), usersCB)

	folderService := service.NewFolderService(folderRepo)
	fileService := service.NewFileService(fileRepo, folderRepo, fileStore, usersClient, cfg.DefaultStorageQuota)

	// Povezivanje na NATS broker za asinhrono objavljivanje dogadjaja (zahtev 2.9 / US 07.01)
	eventBus, natsErr := events.Connect("", "files-service")
	if natsErr != nil {
		log.Printf("[FILES-SERVICE] Upozorenje: NATS broker trenutno nije dostupan (%v). Servis nastavlja rad bez emitovanja dogadjaja.", natsErr)
	} else {
		defer eventBus.Close()
		folderService.SetEventBus(eventBus)
		fileService.SetEventBus(eventBus)
	}

	folderHandler := handler.NewFolderHandler(folderService, fileService)
	fileHandler := handler.NewFileHandler(fileService)

	mux := http.NewServeMux()

	// health check ruta
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()

		mongoStatus := "connected"
		if mongoDB == nil || mongoDB.Ping(ctx) != nil {
			mongoStatus = "disconnected"
		}

		objectStoreStatus := "connected"
		if healthStore, ok := fileStore.(storage.HealthCheckableStore); ok {
			if err := healthStore.Ping(ctx); err != nil {
				objectStoreStatus = "disconnected"
			}
		}

		natsStatus := "disconnected"
		if eventBus.IsConnected() {
			natsStatus = "connected"
		}

		httputil.WriteSuccess(w, http.StatusOK, "files-service je aktivan", map[string]interface{}{
			"service":             "files-service",
			"mongodb":             mongoStatus,
			"storageBackend":      storageType,
			"objectStore":         objectStoreStatus,
			"nats":                natsStatus,
			"usersServiceCircuit": usersCB.Stats(),
			"time":                time.Now().Format(time.RFC3339),
		})
	})

	// rute za upravljanje folderima i preimenovanje uz kontrolu pristupa po ulozi
	rkOrAdmin := []string{"RK", "A"}
	mux.HandleFunc("POST /api/folders", auth.RequireRoles(cfg.JWTSecret, rkOrAdmin, folderHandler.CreateFolder))
	mux.HandleFunc("GET /api/folders", auth.RequireRoles(cfg.JWTSecret, rkOrAdmin, folderHandler.GetFolderContents))
	mux.HandleFunc("/api/folders/", auth.RequireRoles(cfg.JWTSecret, rkOrAdmin, folderHandler.HandleFolderByID))

	// rute za otpremanje datoteka i novih verzija uz kontrolu pristupa po ulozi
	mux.HandleFunc("POST /api/files", auth.RequireRoles(cfg.JWTSecret, rkOrAdmin, fileHandler.UploadFile))
	mux.HandleFunc("GET /api/files", auth.RequireRoles(cfg.JWTSecret, rkOrAdmin, fileHandler.ListFiles))
	mux.HandleFunc("/api/files/", auth.RequireRoles(cfg.JWTSecret, rkOrAdmin, fileHandler.HandleFileByID))

	// eksplicitan timeout za vracanje odgovora korisniku (zahtev 2.6.6 / US 07.05)
	responseTimeout := httputil.LoadResponseTimeout("FILES_SERVICE_RESPONSE_TIMEOUT_MS", 10000)

	server := &http.Server{
		Addr:         ":" + cfg.Port,
		Handler:      httputil.ResponseTimeoutMiddleware(responseTimeout, mux),
		ReadTimeout:  30 * time.Second,
		WriteTimeout: responseTimeout + 5*time.Second,
		IdleTimeout:  60 * time.Second,
	}

	if err := tlsutil.ListenAndServe(server, "files-service", cfg.Port); err != nil {
		log.Fatalf("[FILES-SERVICE] Greska pri pokretanju servera: %v", err)
	}
}
