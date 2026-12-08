package pqstore

import (
	"fmt"

	"github.com/lib/pq"
	"github.com/lib/pq/pqerror"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/statement"
)

// Dialect returns the [dokime.StoreDialect] of Postgres with lib/pq. A fault
// gives the application a *[pq.Error] with the SQLSTATE code of Postgres. The
// codes are 40001 for [dokime.FaultConflict], 40P01 for
// [dokime.FaultDeadlock], 23505 for [dokime.FaultDuplicate], 25006 for
// [dokime.FaultReadOnly], 57014 for [dokime.FaultTimeout], and 25P02 for
// [dokime.FaultTxAborted]. A commit after a fault gives
// [pq.ErrInFailedTransaction], as lib/pq does. [dokime.FaultConnLost] gives a
// [*dokime.StoreFaultError] that wraps [io.ErrUnexpectedEOF].
//
// After a fault in a transaction, the later statements of the transaction
// fail with the code 25P02, as in Postgres.
func Dialect() dokime.StoreDialect {
	d := dialect{}
	return dokime.StoreDialect{
		Classify:       statement.Postgres.Classify,
		FaultError:     d.FaultError,
		AbortStatement: d.AbortStatement,
	}
}

type dialect struct{}

// AbortStatement returns the abort statement of [statement.Postgres].
func (dialect) AbortStatement() string { return statement.Postgres.AbortStatement }

func (dialect) FaultError(fc dokime.FaultContext) error {
	switch fc.Fault {
	case dokime.FaultConflict:
		return pqError(pqerror.TRSerializationFailure, "could not serialize access due to concurrent update")
	case dokime.FaultDeadlock:
		return pqError(pqerror.TRDeadlockDetected, "deadlock detected")
	case dokime.FaultDuplicate:
		e := pqError(pqerror.UniqueViolation,
			fmt.Sprintf("duplicate key value violates unique constraint %q", fc.Constraint))
		e.Constraint = fc.Constraint
		if len(fc.Statement.Targets) > 0 {
			e.Table = fc.Statement.Targets[0]
		}
		return e
	case dokime.FaultReadOnly:
		return pqError(pqerror.ReadOnlySQLTransaction,
			fmt.Sprintf("cannot execute %s in a read-only transaction", fc.Statement.Verb))
	case dokime.FaultTimeout:
		return pqError(pqerror.QueryCanceled, "canceling statement due to statement timeout")
	case dokime.FaultTxAborted:
		if fc.Statement.Verb == "COMMIT" {
			return pq.ErrInFailedTransaction
		}
		return pqError(pqerror.InFailedSQLTransaction,
			"current transaction is aborted, commands ignored until end of transaction block")
	case dokime.FaultConnLost:
		return nil
	default:
		return nil
	}
}

func pqError(code pqerror.Code, msg string) *pq.Error {
	return &pq.Error{Severity: "ERROR", Code: code, Message: msg}
}
