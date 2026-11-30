package repos

import (
	"database/sql"
	"errors"
	"time"

	"github.com/blkhole-sh/blkhole/internal/model"
)

var (
	ErrFactorState   = errors.New("two-factor state or credentials changed")
	ErrFactorInvalid = errors.New("invalid two-factor proof")
	ErrFactorLimited = errors.New("too many two-factor attempts")
)

type FactorAction int

const (
	FactorConfirm FactorAction = iota + 1
	FactorLogin
	FactorDisable
)

// FactorVerifier checks the submitted proof against the sealed secret. A nonmatch
// returns step -1, optionally with a recovery-code digest; err is for internal failures.
type FactorVerifier func(sealed []byte, lastStep int64) (step int64, recoveryHash []byte, err error)

type TwoFactorRepo interface {
	BeginSetup(user *model.User, sealed []byte, now time.Time) error
	Verify(user *model.User, action FactorAction, now time.Time, check FactorVerifier, recoveryHashes [][]byte) error
}

type twoFactorRepo struct{ db *sql.DB }

func NewTwoFactorRepo(db *sql.DB) TwoFactorRepo { return &twoFactorRepo{db} }

// Replacing an unconfirmed seed never changes the account's attempt history.
func (r *twoFactorRepo) BeginSetup(u *model.User, sealed []byte, now time.Time) error {
	res, err := r.db.Exec(`INSERT INTO user_two_factor(user_id, sealed_secret, pending_until)
		SELECT id, ?, ? FROM user WHERE id=? AND password_hash=? AND two_factor_version=?
		ON CONFLICT(user_id) DO UPDATE SET sealed_secret=excluded.sealed_secret, pending_until=excluded.pending_until
		WHERE user_two_factor.pending_until IS NOT NULL`, sealed, now.Add(10*time.Minute).UnixMilli(), u.ID, u.PasswordHash, u.TwoFactorVersion)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return ErrFactorState
	}
	return err
}

func (r *twoFactorRepo) Verify(u *model.User, action FactorAction, now time.Time, check FactorVerifier, recoveryHashes [][]byte) error {
	tx, err := r.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// Write first: SQLite serializes this transaction with all other proofs,
	// password changes, and enrollments before we read any account state.
	if _, err := tx.Exec(`DELETE FROM two_factor_attempt WHERE user_id=? AND attempted_at<=?`, u.ID, now.Add(-5*time.Minute).UnixMilli()); err != nil {
		return err
	}
	var sealed []byte
	var lastStep int64
	var pending sql.NullInt64
	err = tx.QueryRow(`SELECT f.sealed_secret, f.last_step, f.pending_until FROM user_two_factor f
		JOIN user u ON u.id=f.user_id WHERE u.id=? AND u.password_hash=? AND u.two_factor_version=?`, u.ID, u.PasswordHash, u.TwoFactorVersion).Scan(&sealed, &lastStep, &pending)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrFactorState
	}
	if err != nil {
		return err
	}
	switch action {
	case FactorConfirm:
		if !pending.Valid || pending.Int64 <= now.UnixMilli() {
			return ErrFactorState
		}
	case FactorLogin, FactorDisable:
		if pending.Valid {
			return ErrFactorState
		}
	default:
		return ErrFactorState
	}

	// Reserve a guess before running the verifier. Only a failed guess keeps
	// its reservation; a success does not clear any previous failures.
	var reservation int64
	err = tx.QueryRow(`INSERT INTO two_factor_attempt(user_id, attempted_at) SELECT ?, ?
		WHERE (SELECT count(*) FROM two_factor_attempt WHERE user_id=?) < 5 RETURNING rowid`, u.ID, now.UnixMilli(), u.ID).Scan(&reservation)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrFactorLimited
	}
	if err != nil {
		return err
	}
	step, recovery, err := check(sealed, lastStep)
	if err != nil {
		return err
	}
	valid := step >= 0 && step > lastStep
	if valid {
		if _, err := tx.Exec(`UPDATE user_two_factor SET last_step=? WHERE user_id=?`, step, u.ID); err != nil {
			return err
		}
	} else if action != FactorConfirm && len(recovery) > 0 {
		res, err := tx.Exec(`DELETE FROM two_factor_recovery WHERE user_id=? AND digest=?`, u.ID, recovery)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		valid = n == 1
	}
	if !valid {
		if err := tx.Commit(); err != nil {
			return err
		}
		return ErrFactorInvalid
	}

	switch action {
	case FactorConfirm:
		if _, err := tx.Exec(`UPDATE user_two_factor SET pending_until=NULL WHERE user_id=?`, u.ID); err != nil {
			return err
		}
		for _, hash := range recoveryHashes {
			if _, err := tx.Exec(`INSERT INTO two_factor_recovery(user_id,digest) VALUES (?,?)`, u.ID, hash); err != nil {
				return err
			}
		}
	case FactorDisable:
		if _, err := tx.Exec(`DELETE FROM user_two_factor WHERE user_id=?`, u.ID); err != nil {
			return err
		}
	}
	if action != FactorLogin {
		if _, err := tx.Exec(`UPDATE user SET two_factor_version=two_factor_version+1 WHERE id=?`, u.ID); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`DELETE FROM two_factor_attempt WHERE rowid=?`, reservation); err != nil {
		return err
	}
	return tx.Commit()
}
