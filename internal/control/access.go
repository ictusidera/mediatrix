package control

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/ictusidera/mediatrix/internal/config"
)

type principal struct {
	name     string
	hash     [sha256.Size]byte
	operator bool
	policy   config.Application
}

// ConfigureApps must be called before serving. Never fall back to the
// operator credential when an app's token file is missing.
func (s *Server) ConfigureApps(apps []config.Application, logger *slog.Logger) error {
	principals := s.principals[:1:1]
	for _, app := range apps {
		if app.TokenFile == "" {
			return errors.New("application token file is required")
		}
		token, err := config.LoadToken(app.TokenFile)
		if err != nil {
			return err
		}
		hash := sha256.Sum256([]byte(token))
		for _, p := range principals {
			if p.hash == hash {
				return errors.New("API tokens must be unique")
			}
		}
		principals = append(principals, principal{name: app.Name, hash: hash, policy: app})
	}
	s.principals = principals
	s.logger = logger
	return nil
}

func (s *Server) authenticate(r *http.Request) *principal {
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return nil
	}
	scheme, token, ok := strings.Cut(values[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" {
		return nil
	}
	digest := sha256.Sum256([]byte(token))
	var found *principal
	for i, p := range s.principals {
		if subtle.ConstantTimeCompare(digest[:], p.hash[:]) == 1 {
			found = &s.principals[i]
		}
	}
	return found
}

func (p *principal) allows(r *http.Request) bool {
	if p.operator {
		return true
	}
	if r.URL.Path == "/v1/transfers" || strings.HasPrefix(r.URL.Path, "/v1/transfers/") {
		return len(p.policy.SendTo) > 0 || len(p.policy.ReceiveFrom) > 0
	}
	switch r.URL.Path {
	case "/v1/health", "/v1/call":
		// Check the specific service after decoding.
		return true
	case "/v1/files":
		return p.policy.Upload
	case "/v1/files/access":
		return false
	case "/v1/fetch":
		return p.policy.ReadFiles || len(p.policy.FileKeys) > 0
	default:
		return p.canRead("file:sha256:"+strings.TrimPrefix(r.URL.Path, "/v1/files/")) && r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/files/")
	}
}

func (p *principal) canRead(key string) bool {
	return p.operator || p.policy.ReadFiles || slices.Contains(p.policy.FileKeys, key)
}
func (p *principal) canCall(service, method string) bool {
	return p.operator || slices.Contains(p.policy.Services, service) || slices.Contains(p.policy.Methods[service], method)
}

type auditWriter struct {
	http.ResponseWriter
	status         int
	result         string
	unknown        bool
	expected, sent int64
}

func (w *auditWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *auditWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

// Only log known routes. Never log user-provided URLs, credentials or bodies.
func (s *Server) audit(w *auditWriter, r *http.Request, p *principal, start time.Time) {
	route := "other"
	if r.URL.Path == "/v1/transfers" || strings.HasPrefix(r.URL.Path, "/v1/transfers/") {
		route = "/v1/transfers"
	}
	switch r.URL.Path {
	case "/v1/health", "/v1/node", "/v1/services", "/v1/call", "/v1/files", "/v1/files/access", "/v1/fetch":
		route = r.URL.Path
	default:
		if strings.HasPrefix(r.URL.Path, "/v1/files/") {
			route = "/v1/files/{digest}"
		}
	}
	name := "anonymous"
	if p != nil {
		name = p.name
	}
	s.logger.Info("api request", "result", w.result, "outcome_unknown", w.unknown, "download_bytes", w.sent, "expected_bytes", w.expected, "client", name, "route", route, "status", w.status, "duration_ms", time.Since(start).Milliseconds())
}
