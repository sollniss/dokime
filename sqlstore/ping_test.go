package sqlstore_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sollniss/dokime/sqlstore"
)

type pingConn struct {
	recConn

	ping func(context.Context) error
}

func (c pingConn) Ping(ctx context.Context) error {
	c.log.add("PING")
	return c.ping(ctx)
}

type pingConnector struct{ c pingConn }

func (d pingConnector) Connect(context.Context) (driver.Conn, error) { return d.c, nil }
func (d pingConnector) Driver() driver.Driver                        { return recDriver{d.c.log} }

func beginPingDB(t *testing.T, ping func(context.Context) error) (*sql.DB, *recLog) {
	t.Helper()
	log := new(recLog)
	raw := sql.OpenDB(pingConnector{pingConn{recConn{log}, ping}})
	raw.SetMaxOpenConns(1) // the root transaction holds the pool's only connection
	t.Cleanup(func() { _ = raw.Close() })
	return sqlstore.Begin(t, raw, sqlstore.WithStatementSavepoints()), log
}

func TestBegin_PingUsesRootDriverAndPropagatesCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	var nativeErr error
	db, log := beginPingDB(t, func(ctx context.Context) error {
		cancel() // the context ends inside the native ping
		nativeErr = fmt.Errorf("driver ping: %w", ctx.Err())
		return nativeErr
	})
	before := len(log.all())
	if err := db.PingContext(ctx); !errors.Is(err, nativeErr) || !errors.Is(err, context.Canceled) {
		t.Errorf("ping = %v, want the native cancellation error %v", err, nativeErr)
	}
	if got := log.all()[before:]; !slices.Equal(got, []string{"PING"}) {
		t.Errorf("driver calls = %q, want just PING without SQL or savepoints", got)
	}
}

func TestBegin_PingBadConnRetiresRoot(t *testing.T) {
	db, log := beginPingDB(t, func(context.Context) error { return driver.ErrBadConn })
	done := make(chan error, 1)
	go func() { done <- db.PingContext(t.Context()) }()
	select {
	case err := <-done:
		if !errors.Is(err, driver.ErrBadConn) {
			t.Fatalf("bad ping: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("bad ping waited for transaction teardown")
	}
	if _, err := db.ExecContext(t.Context(), "INSERT after"); !errors.Is(err, sql.ErrTxDone) {
		t.Errorf("statement on retired root: %v", err)
	}
	if err := db.PingContext(t.Context()); !errors.Is(err, sql.ErrConnDone) {
		t.Errorf("ping on retired connection: %v", err)
	}
	if got := log.all(); !slices.Contains(got, "ROLLBACK") {
		t.Errorf("missing root rollback: %q", got)
	}
}

func TestBegin_PingWithoutDriverPingerSendsNoSQL(t *testing.T) {
	raw, log := openRecordingDB(t, "")
	t.Cleanup(func() { _ = raw.Close() })
	db := sqlstore.Begin(t, raw, sqlstore.WithStatementSavepoints())
	before := log.all()
	if err := db.PingContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := log.all(); !slices.Equal(got, before) {
		t.Errorf("ping changed driver log: before %q, after %q", before, got)
	}
}
