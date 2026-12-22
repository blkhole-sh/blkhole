package querylog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/blkhole-sh/blkhole/internal/config"
)

const (
	// DefaultSQLTimeout bounds every sandboxed duckdb CLI invocation.
	DefaultSQLTimeout = 5 * time.Second
	// DefaultMaxConcurrentSQL bounds simultaneous DuckDB subprocesses so
	// analytics bursts cannot contend unchecked with DNS serving.
	DefaultMaxConcurrentSQL = 4
	// MaxSQLRows caps the number of rows returned by QuerySQL to protect agent context.
	MaxSQLRows = 500
	// MaxSQLStdoutBytes bounds stdout read from duckdb so wide rows cannot exhaust RAM.
	MaxSQLStdoutBytes = 1 << 20 // 1 MiB
	// maxSQLStderrBytes bounds stderr captured from duckdb for error reporting.
	maxSQLStderrBytes = 64 << 10 // 64 KiB
	// sqlWaitDelay bounds pipe draining on non-Unix platforms after process termination.
	sqlWaitDelay = 500 * time.Millisecond
)

var (
	// ErrDuckDBUnavailable indicates the optional duckdb CLI binary is not installed.
	ErrDuckDBUnavailable = errors.New("duckdb binary is not installed; use get_logs or get_stats instead")
	// ErrSQLTimeout indicates a sandboxed DuckDB query exceeded the execution timeout.
	ErrSQLTimeout = errors.New("query timed out")
	// ErrSQLOutputTooLarge indicates DuckDB stdout exceeded MaxSQLStdoutBytes.
	ErrSQLOutputTooLarge = errors.New("query output exceeded 1 MB limit; add a LIMIT or aggregate your query")
)

// SQLResult holds structured JSON rows returned by a sandboxed DuckDB query.
type SQLResult struct {
	Rows      []map[string]any `json:"rows"`
	RowCount  int              `json:"row_count"`
	Truncated bool             `json:"truncated"`
}

// DuckDBAvailable reports whether the standalone duckdb CLI binary is installed on PATH.
func DuckDBAvailable() bool {
	_, err := exec.LookPath("duckdb")
	return err == nil
}

// DuckDBAvailable reports whether this Engine's configured duckdb binary is executable.
func (e *Engine) DuckDBAvailable() bool {
	_, err := e.resolveDuckDBBinary()
	return err == nil
}

// QuerySQL executes a single read-only SELECT/WITH SQL query against a user's
// Parquet logs inside a short-lived, strictly sandboxed duckdb CLI subprocess.
func (e *Engine) QuerySQL(ctx context.Context, username, userSQL string) (*SQLResult, error) {
	if err := config.ValidateUsername(username); err != nil {
		return nil, fmt.Errorf("invalid username: %w", err)
	}

	// Validate and clean user SQL before flushing or spawning any subprocess.
	cleanedSQL, err := validateUserSQL(userSQL)
	if err != nil {
		return nil, err
	}

	// Flush pending in-memory batches so live DNS traffic is immediately queryable.
	if err := e.FlushUser(username); err != nil {
		return nil, err
	}

	// Return empty result immediately without spawning duckdb when no Parquet files exist.
	userDir := filepath.Join(e.logsDir, username)
	userMu := e.userLock(username)
	userMu.Lock()
	files, err := listUserParquetFiles(userDir, nil, nil)
	userMu.Unlock()
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return &SQLResult{
			Rows:      []map[string]any{},
			RowCount:  0,
			Truncated: false,
		}, nil
	}

	// Ensure duckdb is installed before building the sandboxed script.
	bin, err := e.resolveDuckDBBinary()
	if err != nil {
		return nil, ErrDuckDBUnavailable
	}

	// Canonicalize the user's logs directory (resolving symlinks such as /var -> /private/var)
	// so DuckDB's allowed_directories check matches read_parquet paths reliably.
	absUserDir, err := canonicalDirPath(userDir)
	if err != nil {
		return nil, fmt.Errorf("resolve user logs directory: %w", err)
	}

	// Map the manifest-filtered file list into canonical paths under absUserDir so
	// DuckDB reads the exact deduplicated file set (never double-counting uncleaned
	// batches already merged into a daily YYYY-MM-DD.parquet file).
	absFiles := make([]string, 0, len(files))
	for _, f := range files {
		rel, relErr := filepath.Rel(userDir, f)
		if relErr != nil {
			return nil, fmt.Errorf("resolve relative log path: %w", relErr)
		}
		absFiles = append(absFiles, filepath.Join(absUserDir, rel))
	}

	// Bound aggregate concurrent DuckDB subprocesses to protect DNS latency and memory.
	if e.sqlSem != nil {
		select {
		case e.sqlSem <- struct{}{}:
			defer func() { <-e.sqlSem }()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	script := buildSandboxedSQLScript(absUserDir, absFiles, cleanedSQL)
	return e.runDuckDB(ctx, bin, script, absUserDir)
}

// resolveDuckDBBinary resolves either the configured DuckDBPath override or "duckdb" on PATH.
func (e *Engine) resolveDuckDBBinary() (string, error) {
	name := strings.TrimSpace(e.duckDBPath)
	if name == "" {
		name = "duckdb"
	}
	return exec.LookPath(name)
}

// escapeSQLString escapes single quotes for SQL string literals.
func escapeSQLString(s string) string {
	return strings.ReplaceAll(s, "'", "''")
}

// buildDuckDBSandboxPreamble emits the locked DuckDB security and resource
// configuration statements scoped strictly to absUserDir.
func buildDuckDBSandboxPreamble(absUserDir string) string {
	escapedDir := escapeSQLString(filepath.ToSlash(absUserDir))
	return fmt.Sprintf(
		"SET memory_limit = '128MB';\n"+
			"SET threads = 2;\n"+
			"SET allowed_directories = ['%s'];\n"+
			"SET enable_external_access = false;\n"+
			"SET autoload_known_extensions = false;\n"+
			"SET autoinstall_known_extensions = false;\n"+
			"SET lock_configuration = true;\n",
		escapedDir,
	)
}

// buildSandboxedSQLScript constructs the locked DuckDB configuration preamble,
// the scoped logs view over the explicit manifest-filtered file list, and the
// LIMIT 501 wrapped user query.
func buildSandboxedSQLScript(absUserDir string, absFiles []string, cleanedUserSQL string) string {
	quotedFiles := make([]string, len(absFiles))
	for i, f := range absFiles {
		quotedFiles[i] = "'" + escapeSQLString(filepath.ToSlash(f)) + "'"
	}
	// Placing a newline before the closing parenthesis ensures a trailing "--"
	// comment in cleanedUserSQL cannot comment out the wrapper or LIMIT clause.
	return fmt.Sprintf(
		"%s"+
			"CREATE VIEW logs AS\n"+
			"  SELECT to_timestamp(ts) AS ts, device, domain, blocked\n"+
			"  FROM read_parquet([%s], union_by_name=false);\n"+
			"SELECT * FROM (\n%s\n) AS _blkhole_q LIMIT %d;\n",
		buildDuckDBSandboxPreamble(absUserDir),
		strings.Join(quotedFiles, ", "),
		cleanedUserSQL,
		MaxSQLRows+1,
	)
}

// runDuckDB spawns a short-lived duckdb -bail -json :memory: subprocess under
// timeout, process-group isolation, minimal environment, and capped buffers.
func (e *Engine) runDuckDB(ctx context.Context, bin, script, absUserDir string) (*SQLResult, error) {
	runCtx, cancel := context.WithTimeout(ctx, e.sqlTimeout)
	defer cancel()

	// -bail aborts execution immediately if any preamble SET or SQL statement fails,
	// preventing user SQL from ever running if a sandbox setting fails on an older CLI.
	cmd := exec.Command(bin, "-bail", "-json", ":memory:")
	configureProcessGroup(cmd)
	cmd.WaitDelay = sqlWaitDelay
	cmd.Env = minimalSubprocessEnv()
	cmd.Stdin = strings.NewReader(script)

	stdout := newCappedBuffer(MaxSQLStdoutBytes, func() {
		// Kill runaway output immediately instead of waiting for timeout.
		cancel()
	})
	stderr := newCappedBuffer(maxSQLStderrBytes, nil)
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start duckdb: %w", err)
	}

	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()

	var waitErr error
	timedOut := false
	select {
	case waitErr = <-waitCh:
	case <-runCtx.Done():
		// Terminate the entire process group and reap the child to prevent zombies.
		killProcessGroup(cmd)
		waitErr = <-waitCh
		timedOut = runCtx.Err() == context.DeadlineExceeded
	}

	// Report output cap violation before generic signal/exit errors.
	if stdout.Exceeded() {
		return nil, ErrSQLOutputTooLarge
	}
	if timedOut {
		return nil, fmt.Errorf("%w after %s", ErrSQLTimeout, e.sqlTimeout)
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if waitErr != nil {
		msg := sanitizeDuckDBError(strings.TrimSpace(stderr.String()), absUserDir, e.logsDir)
		if msg == "" {
			msg = waitErr.Error()
		}
		return nil, fmt.Errorf("duckdb query failed: %s", msg)
	}

	return parseDuckDBJSON(stdout.Bytes())
}

// sanitizeDuckDBError redacts server-local absolute log directory paths from
// DuckDB stderr diagnostics before returning errors to callers.
func sanitizeDuckDBError(msg, absUserDir, logsDir string) string {
	if msg == "" {
		return ""
	}
	for _, p := range []string{absUserDir, filepath.ToSlash(absUserDir), logsDir, filepath.ToSlash(logsDir)} {
		if p != "" {
			msg = strings.ReplaceAll(msg, p, "<logs>")
		}
	}
	return msg
}

// parseDuckDBJSON decodes duckdb -json output and enforces the MaxSQLRows cap.
func parseDuckDBJSON(raw []byte) (*SQLResult, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return &SQLResult{
			Rows:      []map[string]any{},
			RowCount:  0,
			Truncated: false,
		}, nil
	}

	var rows []map[string]any
	if err := json.Unmarshal(trimmed, &rows); err != nil {
		return nil, fmt.Errorf("parse duckdb JSON output: %w", err)
	}

	truncated := false
	if len(rows) > MaxSQLRows {
		rows = rows[:MaxSQLRows]
		truncated = true
	}
	if rows == nil {
		rows = []map[string]any{}
	}

	return &SQLResult{
		Rows:      rows,
		RowCount:  len(rows),
		Truncated: truncated,
	}, nil
}

// validateUserSQL enforces a single read-only SELECT or WITH statement with
// balanced parentheses, quotes, and non-nested comments, rejecting any line
// starting with '.' (DuckDB CLI dot-commands such as .shell) and stripping an
// optional trailing ';'.
func validateUserSQL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("sql query is required")
	}

	// Reject any line starting with '.' (after optional leading whitespace) so
	// DuckDB CLI dot-commands (.shell, .system, .open, .read, etc.) can never
	// be interpreted by the CLI line reader even inside multiline tokens.
	for _, line := range strings.Split(trimmed, "\n") {
		if strings.HasPrefix(strings.TrimLeft(line, " \t\r"), ".") {
			return "", fmt.Errorf("CLI dot-commands are not allowed in SQL query")
		}
	}

	var (
		n            = len(trimmed)
		i            = 0
		parenDepth   = 0
		firstKeyword string
		semiPos      = -1
	)

	// Single-pass SQL lexer handling strings, quoted identifiers, dollar-quoted
	// strings, line comments, and non-nested block comments (matching DuckDB CLI).
	for i < n {
		c := trimmed[i]

		// Skip whitespace.
		if unicode.IsSpace(rune(c)) {
			i++
			continue
		}

		// Line comment: -- ... \n
		if c == '-' && i+1 < n && trimmed[i+1] == '-' {
			i += 2
			for i < n && trimmed[i] != '\n' {
				i++
			}
			continue
		}

		// Block comment: reject nested /* so our lexer never diverges from DuckDB CLI,
		// which closes block comments at the first */.
		if c == '/' && i+1 < n && trimmed[i+1] == '*' {
			i += 2
			closed := false
			for i < n {
				if trimmed[i] == '/' && i+1 < n && trimmed[i+1] == '*' {
					return "", fmt.Errorf("nested block comments are not allowed in SQL query")
				}
				if trimmed[i] == '*' && i+1 < n && trimmed[i+1] == '/' {
					i += 2
					closed = true
					break
				}
				i++
			}
			if !closed {
				return "", fmt.Errorf("unclosed block comment in SQL query")
			}
			continue
		}

		// Any non-comment token after a semicolon means multiple statements were supplied.
		if semiPos >= 0 {
			return "", fmt.Errorf("only a single SQL statement is allowed")
		}

		// Single-quoted string literal ('...' with '' escape).
		if c == '\'' {
			i++
			closed := false
			for i < n {
				if trimmed[i] == '\'' {
					if i+1 < n && trimmed[i+1] == '\'' {
						i += 2
						continue
					}
					i++
					closed = true
					break
				}
				i++
			}
			if !closed {
				return "", fmt.Errorf("unclosed string literal in SQL query")
			}
			continue
		}

		// Double-quoted identifier ("..." with "" escape).
		if c == '"' {
			i++
			closed := false
			for i < n {
				if trimmed[i] == '"' {
					if i+1 < n && trimmed[i+1] == '"' {
						i += 2
						continue
					}
					i++
					closed = true
					break
				}
				i++
			}
			if !closed {
				return "", fmt.Errorf("unclosed quoted identifier in SQL query")
			}
			continue
		}

		// Dollar-quoted string ($tag$...$tag$).
		if c == '$' {
			if tag, endIdx, ok := matchDollarTag(trimmed, i); ok {
				closeIdx := strings.Index(trimmed[endIdx:], tag)
				if closeIdx < 0 {
					return "", fmt.Errorf("unclosed dollar-quoted string in SQL query")
				}
				i = endIdx + closeIdx + len(tag)
				continue
			}
		}

		// Semicolon terminates the statement (must be the final non-comment token).
		if c == ';' {
			semiPos = i
			i++
			continue
		}

		// Track parenthesis nesting so the user cannot close our outer SELECT wrapper.
		if c == '(' {
			parenDepth++
			i++
			continue
		}
		if c == ')' {
			parenDepth--
			if parenDepth < 0 {
				return "", fmt.Errorf("unbalanced closing parenthesis in SQL query")
			}
			i++
			continue
		}

		// Capture the very first keyword token to enforce SELECT / WITH.
		if firstKeyword == "" {
			if isSQLIdentStart(c) {
				start := i
				for i < n && isSQLIdentPart(trimmed[i]) {
					i++
				}
				firstKeyword = strings.ToUpper(trimmed[start:i])
				continue
			}
			return "", fmt.Errorf("only read-only SELECT or WITH queries are allowed")
		}

		i++
	}

	if parenDepth != 0 {
		return "", fmt.Errorf("unbalanced parentheses in SQL query")
	}
	if firstKeyword != "SELECT" && firstKeyword != "WITH" {
		return "", fmt.Errorf("only read-only SELECT or WITH queries are allowed")
	}

	if semiPos >= 0 {
		trimmed = strings.TrimSpace(trimmed[:semiPos])
	}
	return trimmed, nil
}

// matchDollarTag parses a PostgreSQL/DuckDB dollar-quote delimiter ($tag$) at pos.
func matchDollarTag(s string, pos int) (tag string, next int, ok bool) {
	if pos >= len(s) || s[pos] != '$' {
		return "", pos, false
	}
	j := pos + 1
	for j < len(s) && s[j] != '$' {
		ch := s[j]
		if !(ch == '_' || (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (j > pos+1 && ch >= '0' && ch <= '9')) {
			return "", pos, false
		}
		j++
	}
	if j >= len(s) || s[j] != '$' {
		return "", pos, false
	}
	return s[pos : j+1], j + 1, true
}

// isSQLIdentStart reports whether b can begin an unquoted SQL keyword/identifier.
func isSQLIdentStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

// isSQLIdentPart reports whether b can continue an unquoted SQL keyword/identifier.
func isSQLIdentPart(b byte) bool {
	return isSQLIdentStart(b) || (b >= '0' && b <= '9')
}

// canonicalDirPath returns an absolute, symlink-resolved directory path.
func canonicalDirPath(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved, nil
	}
	return abs, nil
}

// minimalSubprocessEnv builds a minimal environment for duckdb so host secrets
// (such as BLKHOLE_SECRET) and user ~/.duckdbrc files are never exposed.
func minimalSubprocessEnv() []string {
	env := []string{
		"HOME=/nonexistent",
		"NO_COLOR=1",
	}
	if pathVal, ok := os.LookupEnv("PATH"); ok {
		env = append(env, "PATH="+pathVal)
	}
	return env
}

// cappedBuffer collects up to limit bytes safely across goroutines and invokes
// onExceed once when a write would surpass limit.
type cappedBuffer struct {
	mu       sync.Mutex
	buf      bytes.Buffer
	limit    int
	exceeded bool
	onExceed func()
}

// newCappedBuffer constructs a cappedBuffer limited to limit bytes.
func newCappedBuffer(limit int, onExceed func()) *cappedBuffer {
	return &cappedBuffer{
		limit:    limit,
		onExceed: onExceed,
	}
}

// Write appends up to the remaining capacity and triggers onExceed upon overflow.
func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	var trigger func()
	rem := b.limit - b.buf.Len()
	if len(p) > rem {
		if rem > 0 {
			_, _ = b.buf.Write(p[:rem])
		}
		if !b.exceeded {
			b.exceeded = true
			trigger = b.onExceed
		}
	} else {
		_, _ = b.buf.Write(p)
	}
	b.mu.Unlock()

	if trigger != nil {
		trigger()
	}
	return len(p), nil
}

// Exceeded reports whether writes surpassed the configured byte limit.
func (b *cappedBuffer) Exceeded() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.exceeded
}

// Bytes returns a snapshot copy of the buffered bytes.
func (b *cappedBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]byte(nil), b.buf.Bytes()...)
}

// String returns the buffered contents as a string.
func (b *cappedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
