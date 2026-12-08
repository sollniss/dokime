// This file contains the cancel of a statement of the application whose
// context ended.

package sqlstore

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"reflect"

	"github.com/sollniss/dokime/internal/txwrap"
)

// The package paths of the Postgres drivers.
const (
	pgxDriverPath = "github.com/jackc/pgx"
	pqDriverPath  = "github.com/lib/pq"
)

// cancelOptions returns the [txwrap.CancelStatements] option for the root
// transaction on db. A driver closes its connection or sends a cancel request
// when the context of a statement ends. On the root transaction, that would
// end the transaction of the test. So the store cancels the statement on the
// server from another connection of db, and the application gets the error
// that its driver returns. For a database that the store cannot cancel on,
// cancelOptions returns nil.
func cancelOptions(db *sql.DB, rootTx *sql.Tx) []txwrap.WrapOption {
	t := reflect.TypeOf(db.Driver())
	var idQuery, cancelFormat string
	switch {
	case isPostgresDriver(t):
		idQuery, cancelFormat = "SELECT pg_backend_pid()", "SELECT pg_cancel_backend(%d)"
	case hasDriverPath(t, mysqlDriverPaths):
		idQuery, cancelFormat = "SELECT CONNECTION_ID()", "KILL QUERY %d"
	default:
		return nil
	}
	var id int64
	if err := rootTx.QueryRowContext(context.Background(), idQuery).Scan(&id); err != nil {
		return nil
	}
	// The ID comes from the database as a number, so the statement needs no
	// parameter. KILL QUERY takes no parameter.
	stmt := fmt.Sprintf(cancelFormat, id)
	return []txwrap.WrapOption{txwrap.CancelStatements(func(ctx context.Context) error {
		_, err := db.ExecContext(ctx, stmt)
		return err
	}, cancelReaction(t))}
}

// cancelReaction returns the reaction of the driver of type t to the end of
// the context of a statement.
func cancelReaction(t reflect.Type) func(txwrap.CancelEvent) txwrap.CancelOutcome {
	switch {
	case hasDriverPath(t, []string{pqDriverPath}):
		return pqCancel
	case hasDriverPath(t, []string{pgxDriverPath}):
		return pgxCancel
	default:
		return mysqlCancel
	}
}

// pqCancel is the reaction of lib/pq. lib/pq sends a cancel request, so the
// statement gets the error of the database. For a statement on the
// connection, its watch of the context also marks the connection as bad and
// closes it, even for a context that ended before the statement. The watch of
// a prepared statement keeps the connection, and its statement still runs
// after a context that ended before it.
func pqCancel(ev txwrap.CancelEvent) txwrap.CancelOutcome {
	if ev.Prepared {
		return txwrap.CancelOutcome{Err: ev.DBErr, Run: !ev.Started}
	}
	out := txwrap.CancelOutcome{
		Err: ev.DBErr, Lost: true, LostStmtErr: driver.ErrBadConn, LostEndErr: driver.ErrBadConn,
	}
	if !ev.Started {
		out.Err = driver.ErrBadConn
	}
	return out
}

// pgxCancel is the reaction of pgx. pgx reports a statement that it did not
// send as safe to retry, so its database/sql driver returns
// [driver.ErrBadConn] and keeps the connection. For a context that ends while
// the statement runs, pgx closes its connection. A Commit on the closed
// connection gives an unexported error type of pgx, which
// [driver.ErrBadConn] stands in for.
func pgxCancel(ev txwrap.CancelEvent) txwrap.CancelOutcome {
	if !ev.Started {
		return txwrap.CancelOutcome{Err: driver.ErrBadConn}
	}
	return txwrap.CancelOutcome{
		Err:  &pgxTimeoutError{err: ev.CtxErr},
		Lost: true, LostStmtErr: driver.ErrBadConn, LostEndErr: driver.ErrBadConn,
	}
}

// mysqlCancel is the reaction of the MySQL driver. It checks the context
// before it sends the statement and keeps the connection. For a context that
// ends while the statement runs, it closes its connection. A later statement
// then gets [driver.ErrBadConn], and Commit and Rollback get the error of the
// context.
func mysqlCancel(ev txwrap.CancelEvent) txwrap.CancelOutcome {
	if !ev.Started {
		return txwrap.CancelOutcome{Err: ev.CtxErr}
	}
	return txwrap.CancelOutcome{Err: ev.CtxErr, Lost: true, LostStmtErr: driver.ErrBadConn, LostEndErr: ev.CtxErr}
}

// pgxTimeoutError is the error of pgx for a statement whose context ended. It
// wraps the error of the context.
type pgxTimeoutError struct {
	err error
}

func (e *pgxTimeoutError) Error() string { return "timeout: " + e.err.Error() }
func (e *pgxTimeoutError) Unwrap() error { return e.err }
