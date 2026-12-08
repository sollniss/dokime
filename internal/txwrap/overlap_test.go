package txwrap //nolint:testpackage // This internal test must use unexported parts of the driver.

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
)

func TestBeginTx_OverlapFailsAndReports(t *testing.T) {
	var reported []*OverlapError
	db, _, err := WrapTx(beginFakeTx(t), ReportOverlap(func(_ context.Context, err *OverlapError) {
		reported = append(reported, err)
	}))
	if err != nil {
		t.Fatalf("WrapTx: %v", err)
	}
	tx1, err := beginViaHelper(db)
	if err != nil {
		t.Fatalf("begin tx1: %v", err)
	}

	_, err = beginViaHelper(db)
	overlap, ok := errors.AsType[*OverlapError](err)
	if !ok {
		t.Fatalf("begin tx2: want *OverlapError, got %v", err)
	}
	if overlap.OpenTx != 1 || overlap.Tx != 2 {
		t.Errorf("want tx 2 blocked by tx 1, got tx %d blocked by tx %d", overlap.Tx, overlap.OpenTx)
	}
	if len(reported) != 1 || reported[0] != overlap {
		t.Errorf("want the error reported once, got %v", reported)
	}
	if strings.Contains(err.Error(), "\n") {
		t.Errorf("the error of the code must be 1 line, got %q", err.Error())
	}
	report := overlap.Report()
	// Both stacks go through the helper up to the test, as a withTx helper of
	// an application does.
	for _, want := range []string{"txwrap.beginViaHelper", "txwrap.TestBeginTx_OverlapFailsAndReports"} {
		if strings.Count(report, want) != 2 {
			t.Errorf("both stacks must contain %q, got:\n%s", want, report)
		}
	}
	for _, unwanted := range []string{"database/sql.", "runtime.", "testing."} {
		if strings.Contains(report, unwanted) {
			t.Errorf("the stacks must not contain %q frames, got:\n%s", unwanted, report)
		}
	}

	if err = tx1.Commit(); err != nil {
		t.Fatalf("commit tx1: %v", err)
	}
	tx3, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatalf("begin after commit: %v", err)
	}
	_ = tx3.Rollback()
}

func beginViaHelper(db *sql.DB) (*sql.Tx, error) {
	return db.BeginTx(context.Background(), nil)
}

func TestBeginTx_OverlapWithoutSavepointsPasses(t *testing.T) {
	db, _, err := WrapTx(beginFakeTx(t), SavepointOption(nil), ReportOverlap(func(context.Context, *OverlapError) {
		t.Error("overlap reported without savepoints")
	}))
	if err != nil {
		t.Fatalf("WrapTx: %v", err)
	}
	ctx := t.Context()
	tx1, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin tx1: %v", err)
	}
	defer tx1.Rollback()
	tx2, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin tx2: %v", err)
	}
	_ = tx2.Rollback()
}

func TestBeginTx_WaitsForRollbackOfCanceledTransaction(t *testing.T) {
	db, _, err := WrapTx(beginFakeTx(t), ReportOverlap(func(_ context.Context, err *OverlapError) {
		t.Errorf("overlap reported: %v", err)
	}))
	if err != nil {
		t.Fatalf("WrapTx: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	if _, err = db.BeginTx(ctx, nil); err != nil {
		t.Fatalf("begin tx1: %v", err)
	}
	// The code ends the first transaction only with its context. database/sql
	// rolls it back in the background.
	cancel()
	tx2, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatalf("begin tx2: %v", err)
	}
	_ = tx2.Rollback()
}
