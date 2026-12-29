package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// ClaimHumanScan uses the database clock so every replica observes one cooldown.
// The lease outlasts the hard scan deadline even when a worker crashes.
func (s *Store) ClaimHumanScan(ctx context.Context) (bool, error) {
	return affected(s.DB.ExecContext(ctx, `UPDATE human_feed SET next_at=UTC_TIMESTAMP(3)+INTERVAL 3 MINUTE WHERE id=1 AND next_at<=UTC_TIMESTAMP(3)`))
}

func (s *Store) HumanFeed(ctx context.Context) (raw []byte, failures int, err error) {
	err = s.DB.QueryRowContext(ctx, `SELECT snapshot,failures FROM human_feed WHERE id=1`).Scan(&raw, &failures)
	return
}

func (s *Store) FinishHumanScan(ctx context.Context, raw []byte, delay time.Duration) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE human_feed SET snapshot=COALESCE(?,snapshot),
 failures=IF(?,LEAST(10,failures+1),0),next_at=UTC_TIMESTAMP(3)+INTERVAL ? SECOND WHERE id=1`, raw, raw == nil, int64(delay/time.Second)+1)
	return err
}

type HumanWatch struct {
	UserID                  uint64
	Email, Target, Schedule string
}

// HumanWatches reads the login mailbox only. A team channel can be shared.
func (s *Store) HumanWatches(ctx context.Context, user uint64) ([]HumanWatch, error) {
	return s.humanRules(ctx, " WHERE w.user_id=?", user)
}

// HumanAudience keeps an exhausted watchlist from generating upstream traffic.
// Check again immediately before delivery, since a scan can cross midnight.
func (s *Store) HumanAudience(ctx context.Context, test bool, now time.Time, today string) ([]HumanWatch, error) {
	return s.humanRules(ctx, ` WHERE IF(
		EXISTS (SELECT 1 FROM human_passes p WHERE p.user_id=w.user_id AND p.test_mode=? AND p.revoked=0 AND p.expires_at>?),
		(SELECT COUNT(*) FROM human_deliveries d WHERE d.user_id=w.user_id AND d.bucket=?)<10,
		NOT EXISTS (SELECT 1 FROM human_deliveries f WHERE f.user_id=w.user_id AND f.bucket='free'))`, test, T(now), today)
}

func (s *Store) humanRules(ctx context.Context, where string, args ...any) ([]HumanWatch, error) {
	q := `SELECT w.user_id,u.email,w.target,w.schedule FROM human_watches w JOIN users u ON w.user_id=u.id` + where
	rows, err := s.DB.QueryContext(ctx, q+" ORDER BY w.user_id,w.target", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HumanWatch
	for rows.Next() {
		var w HumanWatch
		if err := rows.Scan(&w.UserID, &w.Email, &w.Target, &w.Schedule); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

func (s *Store) SaveHumanWatch(ctx context.Context, user uint64, target, schedule string) error {
	if schedule == "" {
		_, err := s.DB.ExecContext(ctx, `DELETE FROM human_watches WHERE user_id=? AND target=?`, user, target)
		return err
	}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO human_watches(user_id,target,schedule) VALUES (?,?,?) ON DUPLICATE KEY UPDATE schedule=?`, user, target, schedule, schedule)
	return err
}

func (s *Store) HumanExpiry(ctx context.Context, user uint64, test bool) (time.Time, error) {
	var t Time
	err := s.DB.QueryRowContext(ctx, `SELECT MAX(expires_at) FROM human_passes WHERE user_id=? AND test_mode=? AND revoked=0`, user, test).Scan(&t)
	return t.Time, err
}

func (s *Store) HumanUsage(ctx context.Context, user uint64, bucket string) (int, error) {
	var n int
	err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM human_deliveries WHERE user_id=? AND bucket=?`, user, bucket).Scan(&n)
	return n, err
}

// ClaimHumanMail arbitrates overlapping rules, reopened slots and the last
// available place in the account's daily allowance in a single statement.
func (s *Store) ClaimHumanMail(ctx context.Context, w HumanWatch, key [32]byte, bucket string, ordinal int) (bool, error) {
	return affected(s.DB.ExecContext(ctx, `INSERT IGNORE INTO human_deliveries(user_id,opening,bucket,ordinal)
 SELECT w.user_id,?,?,? FROM human_watches w JOIN users u ON w.user_id=u.id
 WHERE w.user_id=? AND w.target=? AND w.schedule=? AND u.email=?`, key[:], bucket, ordinal, w.UserID, w.Target, w.Schedule, w.Email))
}

func (s *Store) ReleaseHumanMail(ctx context.Context, user uint64, key [32]byte) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM human_deliveries WHERE user_id=? AND opening=?`, user, key[:])
	return err
}

func (s *Store) OpenHumanCheckout(ctx context.Context, user uint64, test bool, id, product string, now time.Time) error {
	// Only one unexpired checkout may reach a buyer, even on two replicas.
	db, ok := s.DB.(beginner)
	if !ok {
		return errors.New("database cannot lock the buyer")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var locked uint64
	if err = tx.QueryRowContext(ctx, `SELECT id FROM users WHERE id=? FOR UPDATE`, user).Scan(&locked); err != nil {
		return err
	}
	var pending int
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM human_passes WHERE user_id=? AND test_mode=? AND revoked=0
		AND (expires_at>? OR (payment_id IS NULL AND opened_at>?))`, user, test, T(now), T(now.Add(-15*time.Minute))).Scan(&pending); err != nil {
		return err
	}
	if pending != 0 {
		return errors.New("appointment checkout or pass still active")
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO human_passes(checkout_id,user_id,test_mode,product,opened_at) VALUES (?,?,?,?,?)`, id, user, test, product, T(now)); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) HumanProduct(ctx context.Context, id string, test bool) (string, error) {
	var product string
	err := s.DB.QueryRowContext(ctx, `SELECT product FROM human_passes WHERE checkout_id=? AND test_mode=?`, id, test).Scan(&product)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return product, err
}

func (s *Store) PayHuman(ctx context.Context, id, payment string, until time.Time) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE human_passes SET payment_id=?,expires_at=? WHERE checkout_id=? AND payment_id IS NULL AND revoked=0`, payment, T(until), id)
	return err
}

func (s *Store) RevokeHuman(ctx context.Context, payment string, test bool) (bool, error) {
	return affected(s.DB.ExecContext(ctx, `UPDATE human_passes SET revoked=1 WHERE payment_id=? AND test_mode=?`, payment, test))
}
