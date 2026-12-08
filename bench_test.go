//go:build bench

package dokime_test

import (
	"context"
	"database/sql"
	"testing"

	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/internal/benchtest"
	"github.com/sollniss/dokime/sqlstore"
)

// The tests in this file are benchmarks. Run them with:
//
//	go test -tags bench -run '^TestBench_' -count 6

func TestBench_StoreOperation(t *testing.T) {
	cases := []struct {
		name string
		run  func(ctx context.Context, db *sql.DB) error
	}{
		{"exec", func(ctx context.Context, db *sql.DB) error {
			_, err := db.ExecContext(ctx, "INSERT INTO items VALUES (?, ?)", 1, "a")
			return err
		}},
		{"query", func(ctx context.Context, db *sql.DB) error {
			rows, err := db.QueryContext(ctx, "SELECT id FROM items WHERE id = ?", 1)
			if err != nil {
				return err
			}
			defer rows.Close()
			return rows.Err()
		}},
		{"transaction", func(ctx context.Context, db *sql.DB) error {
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
		db, _ := openRecordingDB(t)
		httpenv.Run(t, nil, func(s *httpenv.Session) {
			sdb := sqlstore.DB(s)
			benchtest.Run(t, "StoreOperation/"+c.name, func(b *testing.B) {
				for b.Loop() {
					if err := c.run(b.Context(), sdb); err != nil {
						b.Fatal(err)
					}
				}
			})
		}, sqlstore.WithDB(db))
	}
}
