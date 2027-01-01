package querylog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/parquet-go/parquet-go"
)

func TestValidateUserSQL(t *testing.T) {
	valid := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "simple select",
			in:   "SELECT domain, count(*) FROM logs GROUP BY domain;",
			want: "SELECT domain, count(*) FROM logs GROUP BY domain",
		},
		{
			name: "with cte and trailing comment",
			in:   "-- top blocked\nWITH b AS (SELECT * FROM logs WHERE blocked) SELECT domain FROM b -- end",
			want: "-- top blocked\nWITH b AS (SELECT * FROM logs WHERE blocked) SELECT domain FROM b -- end",
		},
		{
			name: "semicolon inside single, dollar quotes, and simple block comment",
			in:   "SELECT * FROM logs WHERE domain = 'a;b' OR device = $$;$$ /* simple comment */;",
			want: "SELECT * FROM logs WHERE domain = 'a;b' OR device = $$;$$ /* simple comment */",
		},
	}

	for _, tc := range valid {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			got, err := validateUserSQL(tc.in)
			if err != nil {
				t.Fatalf("validateUserSQL(%q) unexpected error: %v", tc.in, err)
			}
			if got != tc.want {
				t.Fatalf("validateUserSQL = %q, want %q", got, tc.want)
			}
		})
	}

	invalid := []struct {
		name string
		in   string
	}{
		{"empty", "   "},
		{"multi statement", "SELECT 1; SELECT 2"},
		{"attach", "ATTACH '/tmp/x.db' AS x"},
		{"copy to", "COPY (SELECT * FROM logs) TO '/tmp/out.csv'"},
		{"set config", "SET allowed_directories = ['/']"},
		{"install extension", "INSTALL httpfs"},
		{"load extension", "LOAD httpfs"},
		{"pragma", "PRAGMA version"},
		{"parenthesis breakout", "SELECT 1) UNION ALL SELECT 2 -- ("},
		{"unclosed paren", "SELECT (1"},
		{"unclosed string", "SELECT 'abc"},
		{"unclosed identifier", `SELECT "domain`},
		{"nested block comment", "SELECT 1 /* /* nested */ */"},
		{"nested comment shell injection", "SELECT 1 /* /* x */\n;\n.shell touch /tmp/pwned\n*/"},
		{"dot command on own line", "SELECT 1\n.shell id"},
		{"dot command inside multiline string", "SELECT '\n.shell id'"},
		{"unclosed block comment", "SELECT /* still open 1"},
		{"unclosed dollar quote", "SELECT $tag$hello"},
	}

	for _, tc := range invalid {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			if got, err := validateUserSQL(tc.in); err == nil {
				t.Fatalf("validateUserSQL(%q) succeeded with %q, want error", tc.in, got)
			}
		})
	}
}

func TestBuildSandboxedSQLScript(t *testing.T) {
	files := []string{
		"/data/logs/ari's/2026-12-20.parquet",
		"/data/logs/ari's/2026-12-21/1001.parquet",
	}
	script := buildSandboxedSQLScript("/data/logs/ari's", files, "SELECT * FROM logs -- comment")
	checks := []string{
		"SET memory_limit = '128MB';",
		"SET threads = 2;",
		"SET allowed_directories = ['/data/logs/ari''s'];",
		"SET enable_external_access = false;",
		"SET autoload_known_extensions = false;",
		"SET autoinstall_known_extensions = false;",
		"SET lock_configuration = true;",
		"CREATE VIEW logs AS",
		"COALESCE(list, '') AS list,",
		"COALESCE(source, '') AS source,",
		"COALESCE(rule, '') AS rule",
		"CAST(NULL AS VARCHAR) AS list,",
		"CAST(NULL AS VARCHAR) AS source,",
		"CAST(NULL AS VARCHAR) AS rule",
		"WHERE false",
		"UNION ALL BY NAME",
		"SELECT * FROM read_parquet(['/data/logs/ari''s/2026-12-20.parquet', '/data/logs/ari''s/2026-12-21/1001.parquet'], union_by_name=true)",
		"SELECT * FROM (\nSELECT * FROM logs -- comment\n) AS _blkhole_q LIMIT 501;",
	}
	for _, want := range checks {
		if !strings.Contains(script, want) {
			t.Errorf("sandboxed script missing %q:\n%s", want, script)
		}
	}
	if strings.Contains(script, "**/*.parquet") {
		t.Errorf("sandboxed script must use explicit manifest-filtered file list, not recursive glob:\n%s", script)
	}
}

func TestQuerySQLEmptyLogsAndMissingBinary(t *testing.T) {
	eng := NewEngine(Options{
		LogsDir:    t.TempDir(),
		DuckDBPath: filepath.Join(t.TempDir(), "does-not-exist-duckdb"),
	})

	if eng.DuckDBAvailable() {
		t.Fatal("expected DuckDBAvailable()=false for nonexistent binary")
	}

	// Empty log directory returns 0 rows cleanly WITHOUT spawning duckdb.
	res, err := eng.QuerySQL(context.Background(), "ari", "SELECT * FROM logs")
	if err != nil {
		t.Fatalf("QuerySQL on empty logs returned error: %v", err)
	}
	if res.RowCount != 0 || res.Truncated || len(res.Rows) != 0 {
		t.Fatalf("unexpected empty result: %+v", res)
	}

	// Once at least one Parquet file exists, missing duckdb binary returns ErrDuckDBUnavailable.
	eng.Enqueue("ari", 0, "macbook", "example.com", false, "", "", "")
	_, err = eng.QuerySQL(context.Background(), "ari", "SELECT * FROM logs")
	if !errors.Is(err, ErrDuckDBUnavailable) {
		t.Fatalf("QuerySQL with missing binary error = %v, want ErrDuckDBUnavailable", err)
	}
}

func TestQuerySQLSubprocessControls(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script mock requires POSIX /bin/sh")
	}

	writeMockBin := func(t *testing.T, body string) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "mock-duckdb")
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}

	seedUserLog := func(t *testing.T, eng *Engine) {
		t.Helper()
		eng.Enqueue("ari", 0, "macbook", "example.com", true, "ads", "baseline", "example.com")
		if err := eng.FlushUser("ari"); err != nil {
			t.Fatal(err)
		}
	}

	// 1. 501 rows emitted -> truncated to 500 with Truncated=true, and env secrets stripped.
	t.Run("truncation_and_minimal_env", func(t *testing.T) {
		t.Setenv("BLKHOLE_SECRET", "super-secret-value")
		rows501 := make([]map[string]any, 501)
		for i := range rows501 {
			rows501[i] = map[string]any{"n": i}
		}
		rawJSON, _ := json.Marshal(rows501)
		jsonPath := filepath.Join(t.TempDir(), "rows.json")
		if err := os.WriteFile(jsonPath, rawJSON, 0o600); err != nil {
			t.Fatal(err)
		}

		mock := writeMockBin(t, fmt.Sprintf(`
if [ -n "$BLKHOLE_SECRET" ]; then
  echo "SECRET_LEAKED" >&2
  exit 2
fi
cat %q
`, jsonPath))

		eng := NewEngine(Options{
			LogsDir:    t.TempDir(),
			DuckDBPath: mock,
		})
		seedUserLog(t, eng)

		res, err := eng.QuerySQL(context.Background(), "ari", "SELECT * FROM logs")
		if err != nil {
			t.Fatalf("QuerySQL: %v", err)
		}
		if res.RowCount != MaxSQLRows || len(res.Rows) != MaxSQLRows || !res.Truncated {
			t.Fatalf("expected 500 truncated rows, got count=%d truncated=%v", res.RowCount, res.Truncated)
		}
	})

	// 2. Empty stdout parses cleanly as 0 rows.
	t.Run("empty_stdout", func(t *testing.T) {
		mock := writeMockBin(t, "cat >/dev/null")
		eng := NewEngine(Options{LogsDir: t.TempDir(), DuckDBPath: mock})
		seedUserLog(t, eng)

		res, err := eng.QuerySQL(context.Background(), "ari", "SELECT * FROM logs WHERE false")
		if err != nil {
			t.Fatalf("QuerySQL empty stdout: %v", err)
		}
		if res.RowCount != 0 || res.Truncated {
			t.Fatalf("unexpected empty stdout result: %+v", res)
		}
	})

	// 3. Stdout exceeding 1 MB is killed promptly and returns ErrSQLOutputTooLarge.
	t.Run("stdout_cap", func(t *testing.T) {
		mock := writeMockBin(t, `dd if=/dev/zero bs=1024 count=1200 2>/dev/null | tr '\0' 'a'`)
		eng := NewEngine(Options{LogsDir: t.TempDir(), DuckDBPath: mock})
		seedUserLog(t, eng)

		_, err := eng.QuerySQL(context.Background(), "ari", "SELECT * FROM logs")
		if !errors.Is(err, ErrSQLOutputTooLarge) {
			t.Fatalf("stdout cap err = %v, want ErrSQLOutputTooLarge", err)
		}
	})

	// 4. Runaway subprocess (and its background child) is killed at timeout cleanly.
	t.Run("timeout_process_group_kill", func(t *testing.T) {
		mock := writeMockBin(t, "sleep 30 & wait")
		eng := NewEngine(Options{
			LogsDir:    t.TempDir(),
			DuckDBPath: mock,
			SQLTimeout: 150 * time.Millisecond,
		})
		seedUserLog(t, eng)

		start := time.Now()
		_, err := eng.QuerySQL(context.Background(), "ari", "SELECT * FROM logs")
		elapsed := time.Since(start)
		if !errors.Is(err, ErrSQLTimeout) {
			t.Fatalf("timeout err = %v, want ErrSQLTimeout", err)
		}
		if elapsed > 2*time.Second {
			t.Fatalf("process group kill took too long: %s", elapsed)
		}
	})

	// 5. Non-zero exit surfaces stderr message cleanly with server paths redacted,
	//    and verifies -bail is passed and manifest-filtered files exclude compacted batches.
	t.Run("stderr_error_redaction_and_bail_and_manifest", func(t *testing.T) {
		logsDir := t.TempDir()
		capturedArgs := filepath.Join(t.TempDir(), "args.txt")
		capturedStdin := filepath.Join(t.TempDir(), "stdin.sql")
		mock := writeMockBin(t, fmt.Sprintf(`
printf '%%s\n' "$@" > %q
cat > %q
echo "Binder Error: file %s/ari/2026-12-20.parquet column foo not found" >&2
exit 1
`, capturedArgs, capturedStdin, filepath.ToSlash(logsDir)))

		eng := NewEngine(Options{LogsDir: logsDir, DuckDBPath: mock})
		// Create a daily file recording 1001.parquet as already merged, plus surviving 1001.parquet and new 1002.parquet.
		userDir := filepath.Join(logsDir, "ari")
		batchDir := filepath.Join(userDir, "2026-12-20")
		e1 := Entry{TS: 1700000000, Device: "mac", Domain: "a.example", Blocked: true}
		if err := writeParquetAtomic(filepath.Join(batchDir, "1001.parquet"), []Entry{e1}); err != nil {
			t.Fatal(err)
		}
		if err := writeParquetAtomic(filepath.Join(batchDir, "1002.parquet"), []Entry{e1}); err != nil {
			t.Fatal(err)
		}
		if err := writeParquetAtomic(filepath.Join(userDir, "2026-12-20.parquet"), []Entry{e1}, parquet.KeyValueMetadata(compactedBatchesMetaKey, "1001.parquet")); err != nil {
			t.Fatal(err)
		}

		_, err := eng.QuerySQL(context.Background(), "ari", "SELECT foo FROM logs")
		if err == nil || !strings.Contains(err.Error(), "Binder Error") {
			t.Fatalf("expected stderr error message, got %v", err)
		}
		if strings.Contains(err.Error(), filepath.ToSlash(logsDir)) {
			t.Fatalf("expected server logsDir redacted from error, got %q", err.Error())
		}

		argsRaw, _ := os.ReadFile(capturedArgs)
		if !strings.Contains(string(argsRaw), "-bail") {
			t.Fatalf("expected -bail in duckdb argv, got %q", string(argsRaw))
		}
		stdinRaw, _ := os.ReadFile(capturedStdin)
		if strings.Contains(string(stdinRaw), "1001.parquet") {
			t.Fatalf("already-compacted batch 1001.parquet must be excluded from DuckDB view:\n%s", string(stdinRaw))
		}
		if !strings.Contains(string(stdinRaw), "2026-12-20.parquet") || !strings.Contains(string(stdinRaw), "1002.parquet") {
			t.Fatalf("expected daily file and unmerged batch 1002.parquet in DuckDB view:\n%s", string(stdinRaw))
		}
	})

	// 6. QuerySQL flushes only when pending in-memory entries exist (repeated SQL queries with no new traffic write 0 batch files).
	t.Run("conditional_flush_only_when_pending", func(t *testing.T) {
		logsDir := t.TempDir()
		mock := writeMockBin(t, `cat >/dev/null; printf '[{"c":1}]\n'`)
		now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
		eng := NewEngine(Options{
			LogsDir:    logsDir,
			DuckDBPath: mock,
			Now:        func() time.Time { return now },
		})
		userDir := filepath.Join(logsDir, "ari")

		// Empty user: QuerySQL returns 0 rows and creates no files/dir.
		if res, err := eng.QuerySQL(context.Background(), "ari", "SELECT count(*) AS c FROM logs"); err != nil || res.RowCount != 0 {
			t.Fatalf("empty QuerySQL = (%+v, %v), want 0 rows", res, err)
		}
		if _, err := os.Stat(userDir); !os.IsNotExist(err) {
			t.Fatalf("empty QuerySQL created user dir: %v", err)
		}

		// First query with pending row flushes 1 batch file.
		eng.Enqueue("ari", 0, "macbook", "first.example", true, "ads", "baseline", "first.example")
		if _, err := eng.QuerySQL(context.Background(), "ari", "SELECT count(*) AS c FROM logs"); err != nil {
			t.Fatalf("first QuerySQL: %v", err)
		}
		filesAfter1, err := listUserParquetFiles(userDir, nil, nil)
		if err != nil || len(filesAfter1) != 1 {
			t.Fatalf("files after 1st QuerySQL = (%v, %v), want 1", filesAfter1, err)
		}

		// Repeated queries with no new traffic must NOT write any additional batch files.
		for i := 0; i < 3; i++ {
			if _, err := eng.QuerySQL(context.Background(), "ari", "SELECT count(*) AS c FROM logs"); err != nil {
				t.Fatalf("repeat QuerySQL %d: %v", i, err)
			}
		}
		filesAfterRepeat, err := listUserParquetFiles(userDir, nil, nil)
		if err != nil || len(filesAfterRepeat) != 1 || filesAfterRepeat[0] != filesAfter1[0] {
			t.Fatalf("repeat QuerySQL wrote extra files: before=%v after=%v err=%v", filesAfter1, filesAfterRepeat, err)
		}

		// New pending traffic triggers exactly 1 new batch flush on the next QuerySQL.
		eng.Enqueue("ari", 0, "iphone", "second.example", false, "", "", "")
		if _, err := eng.QuerySQL(context.Background(), "ari", "SELECT count(*) AS c FROM logs"); err != nil {
			t.Fatalf("second pending QuerySQL: %v", err)
		}
		filesAfter2, err := listUserParquetFiles(userDir, nil, nil)
		if err != nil || len(filesAfter2) != 2 {
			t.Fatalf("files after 2nd pending QuerySQL = (%v, %v), want 2", filesAfter2, err)
		}
	})

	// 8. Concurrent current-day compaction cannot remove listed batch files while DuckDB runs.
	t.Run("compaction_waits_for_active_query", func(t *testing.T) {
		startedMarker := filepath.Join(t.TempDir(), "started")
		now := time.Date(2026, 12, 23, 14, 0, 0, 0, time.UTC)
		logsDir := t.TempDir()
		batchDir := filepath.Join(logsDir, "ari", "2026-12-23")
		mock := writeMockBin(t, fmt.Sprintf(`
touch %q
sleep 0.15
if [ ! -d %q ]; then
  echo "BATCH_DIR_REMOVED_DURING_QUERY" >&2
  exit 3
fi
printf '[]\n'
`, startedMarker, batchDir))

		eng := NewEngine(Options{
			LogsDir:    logsDir,
			DuckDBPath: mock,
			Now:        func() time.Time { return now },
		})
		eng.Enqueue("ari", 0, "iphone", "live.example", false, "", "", "")

		queryErrCh := make(chan error, 1)
		go func() {
			_, err := eng.QuerySQL(context.Background(), "ari", "SELECT count(*) AS c FROM logs")
			queryErrCh <- err
		}()

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(startedMarker); err == nil {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if err := eng.CompactAndPrune(); err != nil {
			t.Fatalf("CompactAndPrune during QuerySQL: %v", err)
		}
		if err := <-queryErrCh; err != nil {
			t.Fatalf("QuerySQL failed due to concurrent compaction: %v", err)
		}
	})
}

// TestDuckDBLiveAnalyticsAndSandboxIsolation runs automatically whenever the
// real duckdb CLI binary is installed on PATH (e.g. Docker / CI / dev hosts).
func TestDuckDBLiveAnalyticsAndSandboxIsolation(t *testing.T) {
	if !DuckDBAvailable() {
		t.Skip("duckdb binary not found on PATH")
	}

	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	eng := NewEngine(Options{
		LogsDir:    t.TempDir(),
		Now:        func() time.Time { return now },
		SQLTimeout: 5 * time.Second,
	})

	// Seed compacted yesterday file + live today batch for ari, plus sibling user bob.
	eng.Enqueue("ari", 0, "macbook", "ads.example.com", true, "ads", "baseline", "example.com")
	eng.Enqueue("ari", 0, "macbook", "ads.example.com", true, "ads", "baseline", "example.com")
	eng.Enqueue("bob", 0, "linux", "bob-only.secret", false, "", "", "")
	if err := eng.FlushAll(); err != nil {
		t.Fatal(err)
	}

	now = time.Date(2026, 12, 21, 14, 0, 0, 0, time.UTC)
	if err := eng.CompactAndPrune(); err != nil {
		t.Fatal(err)
	}
	eng.Enqueue("ari", 0, "iphone", "docs.example.com", false, "", "", "")
	eng.Enqueue("ari", 0, "iphone", "tracker.example.com", true, "trackers", "schedule:focus", "tracker.example.com")

	// 1. Complex CTE + GROUP BY + window function across compacted + live batch files.
	res, err := eng.QuerySQL(context.Background(), "ari", `
		WITH per_device AS (
			SELECT
				device,
				count(*) AS total,
				sum(CASE WHEN blocked THEN 1 ELSE 0 END) AS blocked_count
			FROM logs
			GROUP BY device
		)
		SELECT
			device,
			total,
			blocked_count,
			row_number() OVER (ORDER BY device) AS rn
		FROM per_device
		ORDER BY device
	`)
	if err != nil {
		t.Fatalf("live DuckDB CTE query failed: %v", err)
	}
	if res.RowCount != 2 || res.Truncated {
		t.Fatalf("expected 2 device rows, got %+v", res)
	}

	// 2. QuerySQL SELECT-level sandbox isolation (reaches real DuckDB engine):
	//    cross-user reads and host file reads must be denied by DuckDB itself.
	bobDir, _ := canonicalDirPath(filepath.Join(eng.LogsDir(), "bob"))
	selectEscapeAttempts := []struct {
		name string
		sql  string
	}{
		{"relative sibling user parquet", "SELECT * FROM read_parquet('../bob/**/*.parquet')"},
		{"absolute sibling user parquet", fmt.Sprintf("SELECT * FROM read_parquet('%s/**/*.parquet')", filepath.ToSlash(bobDir))},
		{"host etc passwd", "SELECT * FROM read_csv('/etc/passwd', header=false)"},
	}

	for _, tc := range selectEscapeAttempts {
		t.Run("sandbox_select/"+tc.name, func(t *testing.T) {
			out, err := eng.QuerySQL(context.Background(), "ari", tc.sql)
			if err == nil {
				t.Fatalf("sandbox failed to block %s; got %+v", tc.name, out)
			}
			lower := strings.ToLower(err.Error())
			if !strings.Contains(lower, "permission") && !strings.Contains(lower, "disabled") && !strings.Contains(lower, "external") && !strings.Contains(lower, "denied") {
				t.Fatalf("sandbox %s failed with unexpected non-security error: %v", tc.name, err)
			}
		})
	}

	// 3. Direct DuckDB preamble enforcement (bypasses validateUserSQL to prove
	//    lock_configuration, enable_external_access=false, and extension locks
	//    genuinely block tampering inside DuckDB itself).
	ariDir, _ := canonicalDirPath(filepath.Join(eng.LogsDir(), "ari"))
	bin, err := exec.LookPath("duckdb")
	if err != nil {
		t.Fatal(err)
	}
	rawBlockedStatements := []struct {
		name    string
		stmt    string
		wantAny []string
	}{
		{"set enable_external_access", "SET enable_external_access = true;", []string{"lock", "cannot change", "configuration", "invalid"}},
		{"set allowed_directories", "SET allowed_directories = ['/'];", []string{"lock", "cannot change", "configuration", "invalid"}},
		{"attach database", "ATTACH '/tmp/escape.duckdb' AS esc;", []string{"permission", "disabled", "external", "access", "cannot"}},
		{"copy to file", "COPY (SELECT 1) TO '/tmp/leak.csv';", []string{"permission", "disabled", "external", "access", "cannot"}},
		{"install extension", "INSTALL httpfs;", []string{"permission", "disabled", "external", "extension", "autoinstall", "cannot"}},
		{"load extension", "LOAD httpfs;", []string{"permission", "disabled", "external", "extension", "cannot", "not found"}},
	}
	for _, tc := range rawBlockedStatements {
		t.Run("raw_preamble_enforcement/"+tc.name, func(t *testing.T) {
			script := buildDuckDBSandboxPreamble(ariDir) + tc.stmt + "\nSELECT 1;\n"
			cmd := exec.Command(bin, "-bail", "-json", ":memory:")
			cmd.Env = minimalSubprocessEnv()
			cmd.Stdin = strings.NewReader(script)
			out, runErr := cmd.CombinedOutput()
			if runErr == nil {
				t.Fatalf("raw DuckDB preamble failed to block %q; output=%s", tc.stmt, string(out))
			}
			lower := strings.ToLower(string(out))
			matched := false
			for _, sub := range tc.wantAny {
				if strings.Contains(lower, sub) {
					matched = true
					break
				}
			}
			if !matched {
				t.Fatalf("raw DuckDB %q failed with unexpected output (want one of %v): %s", tc.stmt, tc.wantAny, string(out))
			}
		})
	}

	// 4. Runaway query hits configured timeout cleanly.
	shortEng := NewEngine(Options{
		LogsDir:    eng.LogsDir(),
		SQLTimeout: 300 * time.Millisecond,
	})
	if _, err := shortEng.QuerySQL(context.Background(), "ari", "SELECT count(*) FROM range(1000000000) a, range(1000) b"); !errors.Is(err, ErrSQLTimeout) {
		t.Fatalf("runaway live DuckDB query error = %v, want ErrSQLTimeout", err)
	}
}

func TestDuckDBLiveSchemaCompatibility(t *testing.T) {
	if !DuckDBAvailable() {
		t.Skip("duckdb binary not found on PATH")
	}

	dayOld := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	dayNow := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	query := "SELECT domain, blocked, list, source, rule FROM logs ORDER BY domain"

	t.Run("legacy_only", func(t *testing.T) {
		logsDir := t.TempDir()
		eng := NewEngine(Options{LogsDir: logsDir, Now: func() time.Time { return dayNow }})
		writeLegacyParquet(t, filepath.Join(logsDir, "ari", "2026-12-20.parquet"), []legacyEntry{
			{TS: dayOld.Unix(), Device: "macbook", Domain: "legacy.example", Blocked: true},
		})
		res, err := eng.QuerySQL(context.Background(), "ari", query)
		if err != nil {
			t.Fatalf("QuerySQL legacy_only: %v", err)
		}
		if res.RowCount != 1 {
			t.Fatalf("RowCount = %d, want 1", res.RowCount)
		}
		row := res.Rows[0]
		if row["list"] != "" || row["source"] != "" || row["rule"] != "" {
			t.Fatalf("legacy row should coalesce rule columns to empty strings: %+v", row)
		}
	})

	t.Run("mixed_legacy_and_new", func(t *testing.T) {
		logsDir := t.TempDir()
		eng := NewEngine(Options{LogsDir: logsDir, Now: func() time.Time { return dayNow }})
		writeLegacyParquet(t, filepath.Join(logsDir, "ari", "2026-12-20.parquet"), []legacyEntry{
			{TS: dayOld.Unix(), Device: "macbook", Domain: "a-legacy.example", Blocked: true},
		})
		eng.Enqueue("ari", 0, "iphone", "b-new.example", true, "deep-work", "schedule:focus", "new.example")
		res, err := eng.QuerySQL(context.Background(), "ari", query)
		if err != nil {
			t.Fatalf("QuerySQL mixed: %v", err)
		}
		if res.RowCount != 2 {
			t.Fatalf("RowCount = %d, want 2", res.RowCount)
		}
		if res.Rows[0]["list"] != "" || res.Rows[0]["source"] != "" || res.Rows[0]["rule"] != "" {
			t.Fatalf("mixed legacy row = %+v", res.Rows[0])
		}
		if res.Rows[1]["list"] != "deep-work" || res.Rows[1]["source"] != "schedule:focus" || res.Rows[1]["rule"] != "new.example" {
			t.Fatalf("mixed new row = %+v", res.Rows[1])
		}
	})

	t.Run("new_only", func(t *testing.T) {
		eng := NewEngine(Options{LogsDir: t.TempDir(), Now: func() time.Time { return dayNow }})
		eng.Enqueue("ari", 0, "iphone", "a-allowed.example", false, "", "", "")
		eng.Enqueue("ari", 0, "iphone", "b-blocked.example", true, "ads", "baseline", "blocked.example")
		res, err := eng.QuerySQL(context.Background(), "ari", query)
		if err != nil {
			t.Fatalf("QuerySQL new_only: %v", err)
		}
		if res.RowCount != 2 {
			t.Fatalf("RowCount = %d, want 2", res.RowCount)
		}
		if res.Rows[0]["list"] != "" || res.Rows[0]["source"] != "" || res.Rows[0]["rule"] != "" {
			t.Fatalf("new unmatched row = %+v", res.Rows[0])
		}
		if res.Rows[1]["list"] != "ads" || res.Rows[1]["source"] != "baseline" || res.Rows[1]["rule"] != "blocked.example" {
			t.Fatalf("new blocked row = %+v", res.Rows[1])
		}
	})
}
