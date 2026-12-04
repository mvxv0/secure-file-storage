package httputil

import (
	"encoding/json"
	"net/http"
)

type APIResponse struct {
	Success bool        `json:"success"`
	Message string      `json:"message,omitempty"`
	Data    interface{} `json:"data,omitempty"`
	Error   string      `json:"error,omitempty"`
}

func WriteJSON(w http.ResponseWriter, status int, data interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

func WriteSuccess(w http.ResponseWriter, status int, message string, data interface{}) {
	WriteJSON(w, status, APIResponse{
		Success: true,
		Message: message,
		Data:    data,
	})
}

func WriteError(w http.ResponseWriter, status int, errMsg string) {
	WriteJSON(w, status, APIResponse{
		Success: false,
		Error:   errMsg,
	})
}

// WriteFallback vraca kontrolisan odgovor kada zavisni servis nije dostupan (zahtev 2.6.3 / US 07.08).
// Postavlja X-Fallback-Applied zaglavlje i uvek vraca success: false kako sistem nikada ne bi lazno prijavio uspeh.
func WriteFallback(w http.ResponseWriter, status int, unavailableService string, errMsg string, details map[string]interface{}) {
	w.Header().Set("X-Fallback-Applied", "true")
	if unavailableService != "" {
		w.Header().Set("X-Unavailable-Service", unavailableService)
	}

	payload := map[string]interface{}{
		"fallback":           true,
		"degraded":           true,
		"unavailableService": unavailableService,
		"retryable":          true,
	}
	for k, v := range details {
		payload[k] = v
	}

	WriteJSON(w, status, APIResponse{
		Success: false,
		Error:   errMsg,
		Data:    payload,
	})
}

func CORSMiddleware(allowedOrigin string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqOrigin := r.Header.Get("Origin")
		origin := allowedOrigin
		if reqOrigin != "" {
			origin = reqOrigin
		} else if origin == "" {
			origin = "*"
		}

		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
		w.Header().Set("Access-Control-Allow-Credentials", "true")

		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}
