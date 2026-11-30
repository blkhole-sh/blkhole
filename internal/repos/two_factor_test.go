package repos

import (
	"crypto/sha256"
	"database/sql"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	appdb "github.com/blkhole-sh/blkhole/internal/db"
	"github.com/blkhole-sh/blkhole/internal/model"
	"github.com/pressly/goose/v3"
)

func factorDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := appdb.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := appdb.Init(db); err != nil {
		t.Fatal(err)
	}
	return db
}

func factorUser(t *testing.T, db *sql.DB, email string) *model.User {
	t.Helper()
	u := &model.User{Email: email, PasswordHash: "verified hash", TwoFactorEnabled: true, TwoFactorVersion: 99}
	if err := NewUserRepo(db).Create(u); err != nil {
		t.Fatal(err)
	}
	if u.TwoFactorEnabled || u.TwoFactorVersion != 0 {
		t.Fatal("new accounts must start without a factor regardless of input flags")
	}
	return u
}

func factorProof(step int64, code []byte) FactorVerifier {
	return func([]byte, int64) (int64, []byte, error) { return step, code, nil }
}

func requireFactor(t *testing.T, got, want error) {
	t.Helper()
	if !errors.Is(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestTwoFactorConcurrentLifecycle(t *testing.T) {
	db := factorDB(t, filepath.Join(t.TempDir(), "factor.db"))
	u := factorUser(t, db, "user@example.com")
	r := NewTwoFactorRepo(db)
	now := time.Now()
	requireFactor(t, r.BeginSetup(u, []byte("sealed"), now), nil)
	one, two := sha256.Sum256([]byte("first code")), sha256.Sum256([]byte("second code"))
	unused := sha256.Sum256([]byte("unused code"))
	codes := [][]byte{one[:], two[:], unused[:]}
	// Duplicate digests make confirmation fail after proof consumption; retrying
	// the identical proof below demonstrates the transaction rolled back fully.
	if err := r.Verify(u, FactorConfirm, now, factorProof(7, nil), [][]byte{one[:], one[:]}); err == nil {
		t.Fatal("activated despite failure to persist all hashes")
	}
	compete := func(action FactorAction, proof FactorVerifier, hashes [][]byte, loser error) {
		t.Helper()
		start := make(chan struct{})
		results := make(chan error, 2)
		for range 2 {
			go func() { <-start; results <- r.Verify(u, action, now, proof, hashes) }()
		}
		close(start)
		a, b := <-results, <-results
		if !((a == nil && errors.Is(b, loser)) || (b == nil && errors.Is(a, loser))) {
			t.Fatalf("action %v: got %v and %v, want one success and %v", action, a, b, loser)
		}
	}
	compete(FactorConfirm, factorProof(7, nil), codes, ErrFactorState)
	assertState := func(version int64, enabled bool) *model.User {
		t.Helper()
		users := NewUserRepo(db)
		byID, err := users.FindByID(u.ID)
		requireFactor(t, err, nil)
		byEmail, err := users.FindByEmail(u.Email)
		requireFactor(t, err, nil)
		for _, found := range []*model.User{byID, byEmail} {
			if found.TwoFactorVersion != version || found.TwoFactorEnabled != enabled || found.ToDTO().TwoFactorEnabled != enabled {
				t.Fatalf("user version/enabled = %d/%t, want %d/%t", found.TwoFactorVersion, found.TwoFactorEnabled, version, enabled)
			}
		}
		return byID
	}
	// Downgrading must not silently switch off enforcement for an enrolled account.
	if err := goose.DownTo(db, "migrations", 8); err == nil {
		t.Fatal("downgraded while an account still had an active factor")
	}
	original := u
	u = assertState(1, true)
	requireFactor(t, r.BeginSetup(u, []byte("replacement"), now), ErrFactorState)
	requireFactor(t, r.Verify(original, FactorLogin, now, factorProof(8, nil), nil), ErrFactorState)
	requireFactor(t, r.Verify(u, FactorLogin, now, factorProof(7, nil), nil), ErrFactorInvalid)
	compete(FactorLogin, factorProof(8, nil), nil, ErrFactorInvalid)
	compete(FactorLogin, factorProof(-1, one[:]), nil, ErrFactorInvalid)
	compete(FactorDisable, factorProof(-1, two[:]), nil, ErrFactorState)
	assertState(2, false)
	requireFactor(t, r.BeginSetup(original, []byte("stale"), now), ErrFactorState)
	for _, table := range []string{"user_two_factor", "two_factor_recovery"} {
		var count int
		if err := db.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
			t.Fatalf("%s after disable: count=%d, err=%v", table, count, err)
		}
	}
}

func TestTwoFactorSetupBindingAndExpiry(t *testing.T) {
	db := factorDB(t, filepath.Join(t.TempDir(), "factor.db"))
	u := factorUser(t, db, "user@example.com")
	r := NewTwoFactorRepo(db)
	now := time.Now()
	stale := *u
	stale.PasswordHash = "wrong"
	requireFactor(t, r.BeginSetup(&stale, []byte("sealed"), now), ErrFactorState)
	requireFactor(t, r.BeginSetup(u, []byte("sealed"), now), nil)
	never := func([]byte, int64) (int64, []byte, error) {
		t.Fatal("checked proof on invalid state")
		return -1, nil, nil
	}
	requireFactor(t, r.Verify(u, FactorConfirm, now.Add(10*time.Minute), never, nil), ErrFactorState)
	requireFactor(t, r.Verify(u, FactorLogin, now, never, nil), ErrFactorState)
	requireFactor(t, r.BeginSetup(u, []byte("second sealed"), now), nil)
	stale = *u
	u.PasswordHash = "new hash"
	requireFactor(t, NewUserRepo(db).Update(u.ID, u), nil)
	requireFactor(t, r.Verify(&stale, FactorConfirm, now, never, nil), ErrFactorState)
	requireFactor(t, r.Verify(u, FactorConfirm, now, never, nil), ErrFactorState)
	requireFactor(t, r.BeginSetup(u, []byte("fresh"), now), nil)
	proof := func(sealed []byte, last int64) (int64, []byte, error) {
		if string(sealed) != "fresh" || last != -1 {
			t.Fatalf("verifier received sealed=%q, last=%d", sealed, last)
		}
		return 11, nil, nil
	}
	requireFactor(t, r.Verify(u, FactorConfirm, now, proof, nil), nil)
	u.TwoFactorVersion++
	requireFactor(t, r.Verify(u, FactorLogin, now, factorProof(12, nil), nil), nil)
	stale = *u
	u.PasswordHash = "newer hash"
	requireFactor(t, NewUserRepo(db).Update(u.ID, u), nil)
	requireFactor(t, r.Verify(&stale, FactorDisable, now, never, nil), ErrFactorState)
	requireFactor(t, r.Verify(u, FactorLogin, now, factorProof(13, nil), nil), nil)
}

func TestTwoFactorBudgetPersistsAcrossActionsAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "factor.db")
	db := factorDB(t, path)
	u := factorUser(t, db, "user@example.com")
	r := NewTwoFactorRepo(db)
	now := time.Now()
	later := now.Add(2 * time.Minute)
	bad, good := factorProof(-1, nil), factorProof(1, nil)
	requireFactor(t, r.BeginSetup(u, []byte("sealed"), now), nil)
	requireFactor(t, r.Verify(u, FactorConfirm, now, bad, nil), ErrFactorInvalid)
	requireFactor(t, r.BeginSetup(u, []byte("replacement"), later), nil)
	for range 2 {
		requireFactor(t, r.Verify(u, FactorConfirm, later, bad, nil), ErrFactorInvalid)
	}
	broken := errors.New("decryption failed")
	requireFactor(t, r.Verify(u, FactorConfirm, later, func([]byte, int64) (int64, []byte, error) { return -1, nil, broken }, nil), broken)
	requireFactor(t, r.Verify(u, FactorConfirm, later, good, nil), nil)
	u.TwoFactorVersion++
	requireFactor(t, r.Verify(u, FactorLogin, later, bad, nil), ErrFactorInvalid)
	requireFactor(t, r.Verify(u, FactorDisable, later, bad, nil), ErrFactorInvalid)
	requireFactor(t, db.Close(), nil)

	db = factorDB(t, path)
	r = NewTwoFactorRepo(db)
	never := func([]byte, int64) (int64, []byte, error) {
		t.Fatal("checked proof after budget exhausted")
		return -1, nil, nil
	}
	requireFactor(t, r.Verify(u, FactorLogin, now.Add(5*time.Minute-time.Millisecond), never, nil), ErrFactorLimited)
	// Only the oldest failure ages out; the four later ones stay in the window.
	requireFactor(t, r.Verify(u, FactorDisable, now.Add(5*time.Minute), bad, nil), ErrFactorInvalid)
	requireFactor(t, r.Verify(u, FactorLogin, now.Add(5*time.Minute), never, nil), ErrFactorLimited)
	requireFactor(t, r.Verify(u, FactorDisable, later.Add(5*time.Minute), factorProof(2, nil), nil), nil)
}

func TestTwoFactorConcurrentGuessLimit(t *testing.T) {
	db := factorDB(t, filepath.Join(t.TempDir(), "factor.db"))
	u := factorUser(t, db, "one@example.com")
	r := NewTwoFactorRepo(db)
	now := time.Now()
	requireFactor(t, r.BeginSetup(u, []byte("sealed"), now), nil)
	var calls atomic.Int32
	bad := func([]byte, int64) (int64, []byte, error) { calls.Add(1); return -1, nil, nil }
	start := make(chan struct{})
	results := make(chan error, 10)
	for range 10 {
		go func() { <-start; results <- r.Verify(u, FactorConfirm, now, bad, nil) }()
	}
	close(start)
	invalid, limited := 0, 0
	for range 10 {
		switch err := <-results; err {
		case ErrFactorInvalid:
			invalid++
		case ErrFactorLimited:
			limited++
		default:
			t.Fatalf("unexpected result: %v", err)
		}
	}
	if invalid != 5 || limited != 5 || calls.Load() != 5 {
		t.Fatalf("invalid=%d limited=%d verifier calls=%d; want 5 each", invalid, limited, calls.Load())
	}
	requireFactor(t, r.BeginSetup(u, []byte("replacement"), now), nil)
	requireFactor(t, r.Verify(u, FactorConfirm, now, factorProof(1, nil), nil), ErrFactorLimited)
	other := factorUser(t, db, "two@example.com")
	requireFactor(t, r.BeginSetup(other, []byte("sealed2"), now), nil)
	requireFactor(t, r.Verify(other, FactorConfirm, now, factorProof(1, nil), nil), nil)
}
