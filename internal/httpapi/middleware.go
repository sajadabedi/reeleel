package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

type ctxKeyRequestID struct{}

func requestIDFromContext(ctx context.Context) string {
	if v, ok := ctx.Value(ctxKeyRequestID{}).(string); ok {
		return v
	}
	return ""
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (w *statusRecorder) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (s *Server) withRequestContext(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqID := strings.TrimSpace(r.Header.Get("X-Request-Id"))
		if reqID == "" || len(reqID) > 64 {
			reqID = newRequestID()
		}
		w.Header().Set("X-Request-Id", reqID)
		ctx := context.WithValue(r.Context(), ctxKeyRequestID{}, reqID)
		r = r.WithContext(ctx)

		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		start := time.Now()

		defer func() {
			if pv := recover(); pv != nil {
				s.logger.Error("http handler panic recovered", "request_id", reqID, "path", r.URL.Path, "panic", s.redactor.String(strings.TrimSpace(panicMessage(pv))))
				writeError(rec, r, http.StatusInternalServerError, "internal_error", "unexpected internal server error")
			}
		}()

		next.ServeHTTP(rec, r)

		dur := time.Since(start)
		if r.URL.Path == "/healthz" || r.URL.Path == "/metrics" {
			s.logger.Debug("http request", "request_id", reqID, "method", r.Method, "path", r.URL.Path, "status", rec.status, "duration_ms", dur.Milliseconds())
		} else {
			s.logger.Info("http request", "request_id", reqID, "method", r.Method, "path", r.URL.Path, "status", rec.status, "duration_ms", dur.Milliseconds())
		}
	})
}

func (s *Server) requireAPIAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := s.cfg.ServiceAPIToken
		if token == "" {
			next.ServeHTTP(w, r)
			return
		}
		got, ok := extractBearerToken(r.Header.Get("Authorization"))
		if !ok || !constantTimeEquals(got, token) {
			writeError(w, r, http.StatusUnauthorized, "unauthorized", "missing or invalid bearer token")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) requireReadAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.cfg.ServiceAPIToken == "" && s.cfg.StatusAPIToken == "" {
			next.ServeHTTP(w, r)
			return
		}
		if got, ok := extractBearerToken(r.Header.Get("Authorization")); ok &&
			(constantTimeEquals(got, s.cfg.ServiceAPIToken) || constantTimeEquals(got, s.cfg.StatusAPIToken)) {
			next.ServeHTTP(w, r)
			return
		}
		writeError(w, r, http.StatusUnauthorized, "unauthorized", "missing or invalid bearer token")
	})
}

func (s *Server) requireWebhookAuth(next http.Handler, allowQuerySecret bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		expected := s.cfg.WebhookSecret
		if expected == "" {
			expected = s.cfg.ServiceAPIToken
		}
		if expected == "" {
			next.ServeHTTP(w, r)
			return
		}
		if headerSecret := strings.TrimSpace(r.Header.Get("X-Webhook-Secret")); headerSecret != "" {
			if constantTimeEquals(headerSecret, expected) {
				next.ServeHTTP(w, r)
				return
			}
		}
		if bearer, ok := extractBearerToken(r.Header.Get("Authorization")); ok {
			if constantTimeEquals(bearer, expected) {
				next.ServeHTTP(w, r)
				return
			}
		}
		if allowQuerySecret && s.cfg.WebhookSecret != "" {
			if querySecret := strings.TrimSpace(r.URL.Query().Get("secret")); querySecret != "" && constantTimeEquals(querySecret, s.cfg.WebhookSecret) {
				next.ServeHTTP(w, r)
				return
			}
		}
		writeError(w, r, http.StatusUnauthorized, "unauthorized", "missing or invalid webhook authentication")
	})
}

func extractBearerToken(header string) (string, bool) {
	parts := strings.SplitN(strings.TrimSpace(header), " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return "", false
	}
	tok := strings.TrimSpace(parts[1])
	return tok, tok != ""
}

func constantTimeEquals(a, b string) bool {
	if len(a) != len(b) || len(a) == 0 {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func newRequestID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "req_" + hex.EncodeToString(b[:])
}

func panicMessage(v any) string {
	if err, ok := v.(error); ok {
		return err.Error()
	}
	b, _ := json.Marshal(v)
	return string(b)
}

var _ = slog.LevelInfo
