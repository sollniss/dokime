package pgxstore_test

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/statement"
	"github.com/sollniss/dokime/x/pgxstore"
)

func TestDialect_FaultErrorUsesSQLState(t *testing.T) {
	d := pgxstore.Dialect()
	if d.AbortStatement() == "" {
		t.Error("the Postgres dialect must abort a transaction after an injected fault")
	}
	insert := d.Classify(statement.Input{Text: "INSERT INTO users (email) VALUES ($1)"})
	tests := []struct {
		fc   dokime.FaultContext
		code string
	}{
		{dokime.FaultContext{Fault: dokime.FaultConflict, Statement: insert}, "40001"},
		{dokime.FaultContext{Fault: dokime.FaultDeadlock, Statement: insert}, "40P01"},
		{dokime.FaultContext{Fault: dokime.FaultDuplicate, Statement: insert, Constraint: "users_email_key"}, "23505"},
		{dokime.FaultContext{Fault: dokime.FaultReadOnly, Statement: insert}, "25006"},
		{dokime.FaultContext{Fault: dokime.FaultTimeout, Statement: insert}, "57014"},
		{dokime.FaultContext{Fault: dokime.FaultTxAborted, Statement: insert}, "25P02"},
	}
	for _, tt := range tests {
		pgErr, ok := errors.AsType[*pgconn.PgError](d.FaultError(tt.fc))
		if !ok || pgErr.Code != tt.code {
			t.Errorf("FaultError(%s) = %v, want SQLSTATE %s", tt.fc.Fault, pgErr, tt.code)
			continue
		}
		if tt.fc.Constraint != "" && (pgErr.ConstraintName != tt.fc.Constraint || pgErr.TableName != "users") {
			t.Errorf("FaultError(%s) = %#v, want constraint %s on users", tt.fc.Fault, pgErr, tt.fc.Constraint)
		}
	}

	commit := statement.Statement{Verb: "COMMIT", Kind: statement.Tx}
	aborted := d.FaultError(dokime.FaultContext{Fault: dokime.FaultTxAborted, Statement: commit})
	if !errors.Is(aborted, pgx.ErrTxCommitRollback) {
		t.Errorf("commit of an aborted transaction = %v, want pgx.ErrTxCommitRollback", aborted)
	}
	// A lost connection has no Postgres error. dokime then uses its own error.
	if lost := d.FaultError(dokime.FaultContext{Fault: dokime.FaultConnLost, Statement: insert}); lost != nil {
		t.Errorf("FaultError(conn-lost) = %v, want nil", lost)
	}
}
