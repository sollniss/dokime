package pqstore_test

import (
	"errors"
	"testing"

	"github.com/lib/pq"
	"github.com/lib/pq/pqerror"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/statement"
	"github.com/sollniss/dokime/x/pqstore"
)

func TestDialect_FaultsArePqErrors(t *testing.T) {
	for _, c := range []struct {
		fault dokime.Fault
		code  pqerror.Code
	}{
		{dokime.FaultConflict, "40001"},
		{dokime.FaultDeadlock, "40P01"},
		{dokime.FaultDuplicate, "23505"},
		{dokime.FaultReadOnly, "25006"},
		{dokime.FaultTimeout, "57014"},
		{dokime.FaultTxAborted, "25P02"},
	} {
		err := pqstore.Dialect().FaultError(dokime.FaultContext{Fault: c.fault, Constraint: "users_email_key"})
		pqErr, ok := errors.AsType[*pq.Error](err)
		if !ok || pqErr.Code != c.code {
			t.Errorf("%s: error %v, want *pq.Error %s", c.fault, err, c.code)
		}
	}
}

func TestDialect_DuplicateNamesConstraintAndTable(t *testing.T) {
	err := pqstore.Dialect().FaultError(dokime.FaultContext{
		Fault:      dokime.FaultDuplicate,
		Constraint: "users_email_key",
		Statement:  statement.Postgres.Classify(statement.Input{Text: "INSERT INTO users (email) VALUES ($1)"}),
	})
	pqErr, ok := errors.AsType[*pq.Error](err)
	if !ok || pqErr.Constraint != "users_email_key" || pqErr.Table != "users" ||
		pqErr.Message != `duplicate key value violates unique constraint "users_email_key"` {
		t.Errorf("error %#v, want the constraint, the table, and the message of Postgres", err)
	}
}

func TestDialect_CommitAfterFaultIsErrInFailedTransaction(t *testing.T) {
	err := pqstore.Dialect().FaultError(dokime.FaultContext{
		Fault: dokime.FaultTxAborted, Statement: statement.Statement{Verb: "COMMIT"},
	})
	if !errors.Is(err, pq.ErrInFailedTransaction) {
		t.Errorf("error %v, want pq.ErrInFailedTransaction", err)
	}
}
