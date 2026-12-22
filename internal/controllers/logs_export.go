package controllers

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/blkhole-sh/blkhole/internal/middleware"
	"github.com/blkhole-sh/blkhole/internal/querylog"
)

// LogsExportController streams merged Parquet exports of a user's query logs.
type LogsExportController interface {
	Export(w http.ResponseWriter, r *http.Request)
}

type logsExportController struct {
	queryLog *querylog.Engine
}

// NewLogsExportController creates a LogsExportController backed by queryLog.
func NewLogsExportController(ql *querylog.Engine) LogsExportController {
	return &logsExportController{queryLog: ql}
}

// Export streams a merged Parquet file for the authenticated user over the
// optional ?from=&to= window (accepting RFC3339, YYYY-MM-DD, or Unix seconds).
func (c *logsExportController) Export(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")

	username, ok := middleware.SessionUsername(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if c.queryLog == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "query logs are unavailable")
		return
	}

	from, err := parseQueryTime(r.URL.Query().Get("from"), false)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("invalid from parameter: %v", err))
		return
	}
	to, err := parseQueryTime(r.URL.Query().Get("to"), true)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("invalid to parameter: %v", err))
		return
	}
	if from != nil && to != nil && from.After(*to) {
		writeJSONError(w, http.StatusBadRequest, "from must not be after to")
		return
	}

	// Render merged Parquet into a buffer first so read errors can still return JSON 500,
	// while propagating r.Context() to abort promptly if the client disconnects.
	var buf bytes.Buffer
	if _, err := c.queryLog.ExportParquet(r.Context(), &buf, username, from, to); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "failed to export query logs")
		return
	}

	filename := "blkhole-logs-" + sanitizeFilename(username) + ".parquet"
	w.Header().Set("Content-Type", "application/vnd.apache.parquet")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}

// parseQueryTime parses an optional time query parameter in RFC3339, YYYY-MM-DD,
// or Unix seconds format. When endOfDay is true, YYYY-MM-DD maps to 23:59:59Z.
func parseQueryTime(raw string, endOfDay bool) (*time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}

	// 1. Try RFC3339 / RFC3339Nano timestamps.
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		utc := t.UTC()
		return &utc, nil
	}

	// 2. Try date-only YYYY-MM-DD (UTC start or inclusive end of day).
	if d, err := time.Parse("2006-01-02", raw); err == nil {
		utc := d.UTC()
		if endOfDay {
			utc = utc.Add(24*time.Hour - time.Second)
		}
		return &utc, nil
	}

	// 3. Try Unix epoch seconds.
	if sec, err := strconv.ParseInt(raw, 10, 64); err == nil {
		utc := time.Unix(sec, 0).UTC()
		return &utc, nil
	}

	return nil, fmt.Errorf("expected RFC3339, YYYY-MM-DD, or Unix seconds")
}
