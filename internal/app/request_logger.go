package app

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	chimw "github.com/go-chi/chi/v5/middleware"
)

// redactingLogFormatter formats HTTP request logs while redacting bearer-like
// path segments (invite hashes and temporary device download tokens) and
// omitting query strings so sensitive URLs never reach server logs.
type redactingLogFormatter struct {
	writer io.Writer
}

// NewLogEntry builds a per-request LogEntry for chi's RequestLogger middleware.
func (f *redactingLogFormatter) NewLogEntry(r *http.Request) chimw.LogEntry {
	w := f.writer
	if w == nil {
		w = os.Stdout
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return &redactingLogEntry{
		writer:     w,
		method:     r.Method,
		scheme:     scheme,
		host:       r.Host,
		path:       redactRequestPath(r.URL.Path),
		proto:      r.Proto,
		remoteAddr: r.RemoteAddr,
		reqID:      chimw.GetReqID(r.Context()),
	}
}

type redactingLogEntry struct {
	writer     io.Writer
	method     string
	scheme     string
	host       string
	path       string
	proto      string
	remoteAddr string
	reqID      string
}

// Write emits the completed request summary line with method, redacted path,
// client address, status code, bytes written, and latency.
func (e *redactingLogEntry) Write(status, bytes int, _ http.Header, elapsed time.Duration, _ any) {
	prefix := time.Now().Format("2006/01/02 15:04:05")
	if e.reqID != "" {
		prefix += " [" + e.reqID + "]"
	}
	_, _ = fmt.Fprintf(
		e.writer,
		"%s \"%s %s://%s%s %s\" from %s - %03d %dB in %s\n",
		prefix, e.method, e.scheme, e.host, e.path, e.proto, e.remoteAddr, status, bytes, elapsed,
	)
}

// Panic logs recovered handler panics without leaking raw request tokens.
func (e *redactingLogEntry) Panic(v any, stack []byte) {
	log.Printf("panic on %s %s: %v\n%s", e.method, e.path, v, stack)
}

// redactRequestPath replaces invite hash and device download token segments
// with [REDACTED] while preserving route structure for diagnostics.
func redactRequestPath(rawPath string) string {
	// Redact /i/<hash> (and any nested segments).
	if rest, ok := strings.CutPrefix(rawPath, "/i/"); ok && rest != "" {
		if _, tail, hasSlash := strings.Cut(rest, "/"); hasSlash {
			return "/i/[REDACTED]/" + tail
		}
		return "/i/[REDACTED]"
	}

	// Redact /api/invites/<hash> (including /begin and /finish subroutes).
	if rest, ok := strings.CutPrefix(rawPath, "/api/invites/"); ok && rest != "" {
		if _, tail, hasSlash := strings.Cut(rest, "/"); hasSlash {
			return "/api/invites/[REDACTED]/" + tail
		}
		return "/api/invites/[REDACTED]"
	}

	// Redact /d/<token> (including /qr subroute).
	if rest, ok := strings.CutPrefix(rawPath, "/d/"); ok && rest != "" {
		if _, tail, hasSlash := strings.Cut(rest, "/"); hasSlash {
			return "/d/[REDACTED]/" + tail
		}
		return "/d/[REDACTED]"
	}

	return rawPath
}
