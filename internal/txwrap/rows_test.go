package txwrap_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/sollniss/dokime/internal/txwrap"
)

// rowsDriver answers each query with 2 result sets. The first set has
// rowsPerSet rows of an int64 and a []byte column. The driver writes each
// []byte value into the same buffer, as a driver can do. The second set has 1
// row with 1 string column.
type (
	rowsDriver struct{}
	rowsConn   struct{}
	rowsTx     struct{}
	rowsStmt   struct{ query string }
	multiRows  struct {
		set, i  int
		buf     []byte
		nextErr error
	}
)

const rowsPerSet = 50

func (rowsDriver) Open(string) (driver.Conn, error)             { return rowsConn{}, nil }
func (rowsDriver) Connect(context.Context) (driver.Conn, error) { return rowsConn{}, nil }
func (d rowsDriver) Driver() driver.Driver                      { return d }
func (rowsConn) Prepare(q string) (driver.Stmt, error)          { return rowsStmt{q}, nil }
func (rowsConn) Close() error                                   { return nil }
func (rowsConn) Begin() (driver.Tx, error)                      { return rowsTx{}, nil }
func (rowsTx) Commit() error                                    { return nil }
func (rowsTx) Rollback() error                                  { return nil }
func (rowsStmt) Close() error                                   { return nil }
func (rowsStmt) NumInput() int                                  { return -1 }
func (rowsStmt) Exec([]driver.Value) (driver.Result, error)     { return driver.RowsAffected(0), nil }

var errNextSet = errors.New("cannot advance to next result set")

func (s rowsStmt) Query([]driver.Value) (driver.Rows, error) {
	r := &multiRows{buf: make([]byte, 8)}
	if s.query == "SELECT broken" {
		r.nextErr = errNextSet
	}
	return r, nil
}

func (r *multiRows) Columns() []string {
	if r.set == 0 {
		return []string{"n", "b"}
	}
	return []string{"s"}
}
func (r *multiRows) Close() error { return nil }
func (r *multiRows) Next(dest []driver.Value) error {
	if r.set == 0 {
		if r.i >= rowsPerSet {
			return io.EOF
		}
		r.buf = fmt.Appendf(r.buf[:0], "row-%03d", r.i)
		dest[0], dest[1] = int64(r.i), r.buf
		r.i++
		return nil
	}
	if r.i >= 1 {
		return io.EOF
	}
	dest[0] = "second"
	r.i++
	return nil
}
func (r *multiRows) HasNextResultSet() bool { return r.set == 0 }
func (r *multiRows) NextResultSet() error {
	if r.nextErr != nil {
		return r.nextErr
	}
	if r.set > 0 {
		return io.EOF
	}
	r.set, r.i = 1, 0
	return nil
}

func openRowsDB(t *testing.T) *sql.DB {
	t.Helper()
	ctx := t.Context()
	raw := sql.OpenDB(rowsDriver{})
	t.Cleanup(func() { _ = raw.Close() })
	tx, err := raw.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	db, _, err := txwrap.WrapTx(tx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestQuery_ReportsNextResultSetError(t *testing.T) {
	db := openRowsDB(t)
	rows, err := db.QueryContext(t.Context(), "SELECT broken")
	if rows != nil {
		defer rows.Close()
		t.Errorf("query returned partial results; rows.Err() = %v", rows.Err())
	}
	if !errors.Is(err, errNextSet) {
		t.Errorf("got %v, want %v", err, errNextSet)
	}
}

func TestQuery_BuffersAllRowsAndResultSets(t *testing.T) {
	db := openRowsDB(t)
	rows, err := db.QueryContext(t.Context(), "SELECT")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	i := 0
	for rows.Next() {
		var n int64
		var b []byte
		if err = rows.Scan(&n, &b); err != nil {
			t.Fatal(err)
		}
		if want := fmt.Sprintf("row-%03d", i); n != int64(i) || string(b) != want {
			t.Errorf("row %d = (%d, %q), want (%d, %q)", i, n, b, i, want)
		}
		i++
	}
	if i != rowsPerSet {
		t.Errorf("got %d rows, want %d", i, rowsPerSet)
	}
	if !rows.NextResultSet() {
		t.Fatal("expected a second result set")
	}
	cols, _ := rows.Columns()
	if len(cols) != 1 || cols[0] != "s" {
		t.Errorf("columns of the second set = %q", cols)
	}
	var s string
	if !rows.Next() {
		t.Fatal("expected a row in the second set")
	}
	if err = rows.Scan(&s); err != nil || s != "second" {
		t.Errorf("second set: %q, %v", s, err)
	}
	if rows.Next() {
		t.Error("the second set has only 1 row")
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
}
