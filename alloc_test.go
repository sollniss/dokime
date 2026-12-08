//go:build allocs

package dokime_test

import (
	"context"
	"database/sql"
	"runtime"
	"testing"

	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/sqlstore"
)

// The test in this file measures the allocations of 1 operation of the
// application on a SQL store. The count includes the work of dokime for the
// call log and for the rules.
//
// Each limit is the current count. A change that adds an allocation to the
// hot path fails here. If a change removes allocations, lower the limit. The
// counts depend on the Go version, so the test runs only with the build tag
// "allocs". Run it with task test-allocs.

const allocRuns = 200

// checkAllocs fails the test if the mean of the allocations of fn is above
// limit. It logs the count, so a lower count shows that the limit can go
// down. The count is the lowest of 3 measurements, because other goroutines
// of the process can add allocations to a measurement.
//
// The measurement runs with 1 P. database/sql starts a goroutine for each
// transaction. A new goroutine allocates only if no ended goroutine is free
// for reuse, and with more than 1 P that depends on the schedule.
func checkAllocs(t *testing.T, limit float64, fn func()) {
	t.Helper()
	if raceEnabled {
		t.Skip("the race detector adds allocations")
	}
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	got := testing.AllocsPerRun(allocRuns, fn)
	for range 2 {
		got = min(got, testing.AllocsPerRun(allocRuns, fn))
	}
	t.Logf("allocations: %v (limit %v)", got, limit)
	if got > limit {
		t.Errorf("allocations: got %v, want at most %v", got, limit)
	}
}

func TestAllocs_StoreOperationsStayWithinLimit(t *testing.T) {
	const multiLine = `
		INSERT INTO items
		VALUES (1)`
	cases := []struct {
		name  string
		limit float64
		run   func(ctx context.Context, db *sql.DB) error
	}{
		{"exec", 5, func(ctx context.Context, db *sql.DB) error {
			_, err := db.ExecContext(ctx, "INSERT INTO items VALUES (1)")
			return err
		}},
		{"multi-line exec", 5, func(ctx context.Context, db *sql.DB) error {
			_, err := db.ExecContext(ctx, multiLine)
			return err
		}},
		{"exec with args", 9, func(ctx context.Context, db *sql.DB) error {
			_, err := db.ExecContext(ctx, "INSERT INTO items VALUES (?, ?)", 1, "a")
			return err
		}},
		{"query", 22, func(ctx context.Context, db *sql.DB) error {
			rows, err := db.QueryContext(ctx, "SELECT id FROM items")
			if err != nil {
				return err
			}
			defer rows.Close()
			return rows.Err()
		}},
		{"transaction", 28, func(ctx context.Context, db *sql.DB) error {
			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, "INSERT INTO items VALUES (1)"); err != nil {
				return err
			}
			return tx.Commit()
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db, _ := openRecordingDB(t)
			httpenv.Run(t, nil, func(s *httpenv.Session) {
				sdb := sqlstore.DB(s)
				// A context that can end makes database/sql allocate for each query.
				ctx := context.Background() //nolint:usetesting // The limits count dokime only.
				checkAllocs(t, c.limit, func() {
					if err := c.run(ctx, sdb); err != nil {
						t.Fatal(err)
					}
				})
			}, sqlstore.WithDB(db))
		})
	}
}
