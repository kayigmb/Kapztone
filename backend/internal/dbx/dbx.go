// Package dbx holds small Postgres helpers shared by the stores.
package dbx

import (
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const uniqueViolation = "23505" // Postgres error code

// UniqueViolation reports whether err is a broken unique rule, and which
// index or constraint it was.
func UniqueViolation(err error) (constraint string, ok bool) {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == uniqueViolation {
		return pgErr.ConstraintName, true
	}
	return "", false
}

// Was wraps a row scanner for an UPDATE ... RETURNING old.a, old.b, <columns>
// (Postgres 18+): the leading old values go into old, the rest to scan. With
// no old it returns scan itself.
func Was[T any](scan pgx.RowToFunc[T], old ...any) pgx.RowToFunc[T] {
	if len(old) == 0 {
		return scan
	}
	return func(row pgx.CollectableRow) (T, error) { return scan(prefixed{row, old}) }
}

type prefixed struct {
	pgx.CollectableRow
	old []any
}

func (r prefixed) Scan(dest ...any) error {
	return r.CollectableRow.Scan(append(append([]any{}, r.old...), dest...)...)
}

// One collects exactly one row with scan; no row is notFound. With old, the
// query returns those old.* values first (Was).
func One[T any](notFound error, scan pgx.RowToFunc[T], old ...any) func(pgx.Rows, error) (T, error) {
	return func(rows pgx.Rows, err error) (T, error) {
		var zero T
		if err != nil {
			return zero, err
		}
		v, err := pgx.CollectExactlyOneRow(rows, Was(scan, old...))
		if errors.Is(err, pgx.ErrNoRows) {
			return zero, notFound
		}
		return v, err
	}
}
