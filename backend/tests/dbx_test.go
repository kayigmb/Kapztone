package tests

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/kayigmb/chaintrack/backend/internal/dbx"
)

// fakeRow hands its values to Scan in order, as a RETURNING row would.
type fakeRow struct{ vals []string }

func (r fakeRow) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r fakeRow) Values() ([]any, error)                       { return nil, nil }
func (r fakeRow) RawValues() [][]byte                          { return nil }
func (r fakeRow) Scan(dest ...any) error {
	for i, d := range dest {
		*d.(*string) = r.vals[i]
	}
	return nil
}

// Was splits RETURNING old.a, old.b, <columns>: leading values to old, the rest to scan.
func TestWasSplitsOldValues(t *testing.T) {
	scan := func(row pgx.CollectableRow) (string, error) {
		var v string
		return v, row.Scan(&v)
	}
	var oldA, oldB string
	got, err := dbx.Was(scan, &oldA, &oldB)(fakeRow{[]string{"pending", "k1", "row"}})
	if err != nil || oldA != "pending" || oldB != "k1" || got != "row" {
		t.Fatalf("got %q, old %q %q, err %v", got, oldA, oldB, err)
	}
	if got, _ := dbx.Was(scan)(fakeRow{[]string{"plain"}}); got != "plain" {
		t.Fatalf("no old values: got %q", got)
	}
}
