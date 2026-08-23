package obs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"net/http"
	"time"
)

// requestIDKey is the context key carrying the per-request id.
type requestIDKey struct{}

// RequestID returns the id assigned to this request, or "" outside a request.
func RequestID(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}

// newRequestID returns 16 hex characters. crypto/rand rather than a counter so
// ids stay unique across restarts -- a counter would restart at 1 and make two
// different requests from two different runs indistinguishable in a log archive.
func newRequestID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		// rand.Read does not fail in practice; if it ever did, an empty id is
		// better than refusing to serve the request.
		return ""
	}
	return hex.EncodeToString(b[:])
}

// statusRecorder captures the status code and response size, which the
// ResponseWriter does not otherwise expose to a middleware.
type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (r *statusRecorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK // an implicit 200 from a bare Write
	}
	n, err := r.ResponseWriter.Write(b)
	r.bytes += n
	return n, err
}

// RequestLogger logs one line per request with method, path, status and latency,
// and attaches a request id to the context so anything logged deeper in the
// handler can be tied back to the call that caused it.
//
// The polling dashboard hits /api/state several times a second, which would bury
// everything else at info level. Reads of that endpoint are therefore logged at
// debug; everything else, and every error, stays at info or above.
func RequestLogger(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := newRequestID()
		ctx := context.WithValue(r.Context(), requestIDKey{}, id)
		r = r.WithContext(ctx)

		w.Header().Set("X-Request-Id", id)
		rec := &statusRecorder{ResponseWriter: w}
		start := time.Now()
		next.ServeHTTP(rec, r)
		elapsed := time.Since(start)

		if rec.status == 0 {
			rec.status = http.StatusOK // handler wrote nothing at all
		}

		attrs := []any{
			KeyEvent, EventHTTPRequest,
			KeyRequestID, id,
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			KeyDuration, elapsed.Milliseconds(),
			"bytes", rec.bytes,
		}
		if actor := Actor(r.Context()); actor != "" {
			attrs = append(attrs, KeyActor, actor)
		}

		switch {
		case rec.status >= 500:
			log.Error("request failed", attrs...)
		case rec.status >= 400:
			log.Warn("request rejected", attrs...)
		case isHighFrequencyRead(r):
			log.Debug("request", attrs...)
		default:
			log.Info("request", attrs...)
		}
	})
}

// isHighFrequencyRead reports whether this is the dashboard's polling read, which
// is logged at debug so it does not drown the log at info level.
func isHighFrequencyRead(r *http.Request) bool {
	return r.Method == http.MethodGet &&
		(r.URL.Path == "/api/state" || r.URL.Path == "/metrics")
}

// actorKey carries the authenticated identity, set by the auth middleware.
type actorKey struct{}

// WithActor tags a request context with the authenticated identity.
func WithActor(ctx context.Context, actor string) context.Context {
	return context.WithValue(ctx, actorKey{}, actor)
}

// Actor returns the authenticated identity for this request, or "" when the
// request is unauthenticated.
func Actor(ctx context.Context) string {
	a, _ := ctx.Value(actorKey{}).(string)
	return a
}
