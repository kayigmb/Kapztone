package attestation

import (
	"context"
	"io"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/kayigmb/chaintrack/backend/internal/logx"
	"github.com/kayigmb/chaintrack/backend/internal/upload"
)

// Retrying failed IPFS copies: every RetryEvery the certificates whose copy
// failed (and so have an ipfs_next_at) are pinned again once it is due. Each failure doubles the wait, from
// RetryFirst up to RetryLongest; after RetryMaxAttempts it stops (the file
// stays in the bucket and its hash on the chain, which is what proves it).
const (
	RetryEvery       = time.Minute
	RetryFirst       = time.Minute
	RetryLongest     = 6 * time.Hour
	RetryMaxAttempts = 10
	retryBatch       = 10
	// A claimed batch is hidden from other processes this long while it is
	// pinned; one that dies mid-batch leaves it to be retried after that.
	retryLease = 10 * time.Minute
)

// Backoff is how long to wait after the given number of failed attempts.
func Backoff(attempts int) time.Duration {
	d := RetryFirst
	for i := 1; i < attempts && d < RetryLongest; i++ {
		d *= 2
	}
	return min(d, RetryLongest)
}

// PinFunc copies a file to IPFS and returns its content id (Pinata.Pin).
type PinFunc func(ctx context.Context, name string, content io.Reader) (string, error)

// Retrier pins certificates whose first copy to IPFS failed.
type Retrier struct {
	Store Store
	Files *upload.Bucket
	Pin   PinFunc
	Now   func() time.Time // nil: time.Now
}

func (r *Retrier) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// Run retries until ctx ends.
func (r *Retrier) Run(ctx context.Context) {
	t := time.NewTicker(RetryEvery)
	defer t.Stop()
	for {
		if n, err := r.RetryDue(ctx); err != nil {
			logx.From(ctx).Error("ipfs retry round failed", logx.KeyError, err)
		} else if n > 0 {
			logx.From(ctx).Info("ipfs retry round", "tried", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// RetryDue tries each due certificate once and reports how many it tried.
// Rows are claimed with SKIP LOCKED and leased (ipfs_next_at moves retryLease
// ahead) in one statement, so two API processes never pin the same one and no
// transaction or row lock is held while files are read and pinned. The
// outcomes are written back in one statement.
func (r *Retrier) RetryDue(ctx context.Context) (int, error) {
	now := r.now()
	rows, err := r.Store.Pool.Query(ctx,
		`UPDATE attestations a SET ipfs_next_at = $4
		 FROM (SELECT id FROM attestations
		       WHERE ipfs_cid IS NULL AND NOT is_deleted AND ipfs_attempts < $1 AND ipfs_next_at <= $2
		       ORDER BY ipfs_next_at LIMIT $3 FOR UPDATE SKIP LOCKED) due
		 WHERE a.id = due.id
		 RETURNING a.id::text, a.file_name, a.storage_key, a.ipfs_attempts`,
		RetryMaxAttempts, now, retryBatch, now.Add(retryLease))
	if err != nil {
		return 0, err
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (duePin, error) {
		var d duePin
		return d, row.Scan(&d.id, &d.name, &d.key, &d.attempts)
	})
	if err != nil || len(list) == 0 {
		return 0, err
	}
	ids := make([]string, len(list))
	cids, errs := make([]*string, len(list)), make([]*string, len(list))
	nexts := make([]*time.Time, len(list))
	for i, d := range list {
		ids[i] = d.id
		cids[i], errs[i], nexts[i] = r.retry(ctx, d)
	}
	// A pin leaves its cid; a failure counts an attempt and pushes the next try back.
	_, err = r.Store.Pool.Exec(ctx,
		`UPDATE attestations a SET ipfs_cid = COALESCE(v.cid, a.ipfs_cid), ipfs_last_error = v.err,
		        ipfs_attempts = a.ipfs_attempts + CASE WHEN v.cid IS NULL THEN 1 ELSE 0 END,
		        ipfs_next_at = COALESCE(v.next, a.ipfs_next_at)
		 FROM unnest($1::uuid[], $2::text[], $3::text[], $4::timestamptz[]) AS v (id, cid, err, next)
		 WHERE a.id = v.id`, ids, cids, errs, nexts)
	return len(list), err
}

type duePin struct {
	id, name, key string
	attempts      int
}

// retry pins one certificate again: its cid, or the error and when to try next.
func (r *Retrier) retry(ctx context.Context, d duePin) (cid, errText *string, next *time.Time) {
	got, pinErr := r.pinOne(ctx, d.name, d.key)
	log := logx.From(ctx).With("attestation_id", d.id, "attempt", d.attempts+1)
	if pinErr == nil {
		log.Info("ipfs pinned on retry", "cid", got)
		return &got, nil, nil
	}
	at, msg := r.now().Add(Backoff(d.attempts+1)), pinErr.Error()
	log.Warn("ipfs pin failed again", "next_at", at, logx.KeyError, pinErr)
	return nil, &msg, &at
}

func (r *Retrier) pinOne(ctx context.Context, name, key string) (string, error) {
	f, err := r.Files.Open(ctx, key)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return r.Pin(ctx, name, f)
}

// RecordPinFailure notes the first failed copy, so the retrier picks it up after the first wait.
func (s Store) RecordPinFailure(ctx context.Context, id string, at time.Time, err error) error {
	_, dbErr := s.Pool.Exec(ctx,
		`UPDATE attestations SET ipfs_attempts = 1, ipfs_next_at = $2, ipfs_last_error = $3 WHERE id = $1::uuid`,
		id, at.Add(Backoff(1)), err.Error())
	return dbErr
}
