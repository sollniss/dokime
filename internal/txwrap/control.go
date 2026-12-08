package txwrap

import (
	"context"
	"database/sql/driver"

	"github.com/sollniss/dokime/statement"
)

// This file contains the code for the transaction statements in the SQL text,
// for example db.Exec("COMMIT"). Such a statement ends the wrapped transaction.
// The [statement.SQLDialect] of the store reads the first words of each
// statement of the string, so it also finds a COMMIT after another statement.

// IsolationError is the error of a statement that can end the transaction of
// the test. Examples are a COMMIT in a string with another statement, and a
// CREATE TABLE on MySQL.
type IsolationError struct {
	// Statement is the SQL text.
	Statement string
	reason    string
}

// Error returns a short text, because the code can log the error or send it
// to a client.
func (e *IsolationError) Error() string {
	return "dokime: this statement would end the transaction of the test and break test isolation: " + e.reason
}

// ReportIsolation sets the function that gets each [IsolationError]. The code
// can ignore the error, so the caller of [WrapTx] uses the function to fail
// the test.
func ReportIsolation(fn func(context.Context, *IsolationError)) WrapOption {
	return func(c *state) error {
		c.onIsolation = fn
		return nil
	}
}

// Dialect sets the SQL dialect that finds the transaction statements. Without
// it, txwrap uses [statement.GenericSQL].
func Dialect(d *statement.SQLDialect) WrapOption {
	return func(c *state) error {
		c.dialect = d
		return nil
	}
}

// control runs the transaction statement in the SQL text of the code on this
// connection. A BEGIN starts a transaction of the code, as [conn.BeginTx]
// does. A COMMIT or a ROLLBACK ends it. A COMMIT or a ROLLBACK without a
// transaction does nothing, as in Postgres and MySQL. A savepoint statement
// runs unchanged. If handled is false, the statement runs unchanged.
//
// The statements of [Savepoint] always run as they are. The rollback to a
// savepoint of some dialects looks like a ROLLBACK, for example ROLLBACK
// TRANSACTION with the name of the savepoint in SQL Server.
func (c *conn) control(ctx context.Context, query string) (handled bool, err error) {
	if isUnguarded(ctx) {
		return false, nil
	}
	d := c.st.dialect
	if d == nil {
		d = statement.GenericSQL
	}
	ctl := d.TxControl(query)
	if ctl.Later != statement.TxNone {
		return true, c.reject(ctx, query, "a transaction control statement must be the only statement of the string")
	}
	switch ctl.Effect { //nolint:exhaustive // The savepoint statements run as they are.
	case statement.TxBegin, statement.TxCommit, statement.TxRollback, statement.TxImplicitCommit:
	default:
		return false, nil
	}
	switch {
	case ctl.More:
		return true, c.reject(ctx, query, "a transaction control statement must be the only statement of the string")
	case ctl.Effect == statement.TxImplicitCommit:
		return true, c.reject(ctx, query, d.Name+" ends the transaction for this statement")
	case ctl.Effect == statement.TxBegin:
		if c.cur != nil {
			return true, c.reject(ctx, query, "BEGIN while this connection has an open transaction")
		}
		_, err = c.begin(ctx, false)
		return true, err
	}
	t := c.cur
	if t == nil {
		return true, nil
	}
	if ctl.Effect == statement.TxCommit {
		err = t.Commit()
	} else {
		err = t.Rollback()
	}
	if err == nil && ctl.Chain {
		var next *saveTx
		if next, err = c.begin(ctx, false); err == nil {
			// The next transaction continues in t. For a *sql.Tx,
			// database/sql later calls Commit or Rollback on t, not on next.
			t.adopt(next)
			c.cur = t
		}
	}
	return true, err
}

func (c *conn) reject(ctx context.Context, query, reason string) error {
	err := &IsolationError{Statement: query, reason: reason}
	if c.st.onIsolation != nil {
		c.st.onIsolation(ctx, err)
	}
	return err
}

// emptyRows is the result of a transaction statement for Query.
func emptyRows() driver.Rows { return &rowSets{sets: []*rows{{}}} }
