package pgxstore

import (
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/statement"
)

const (
	codeSerializationFailure = "40001"
	codeDeadlockDetected     = "40P01"
	codeUniqueViolation      = "23505"
	codeReadOnlyTransaction  = "25006"
	codeQueryCanceled        = "57014"
	codeInFailedTransaction  = "25P02"
)

const severityError = "ERROR"

// Dialect returns the [dokime.StoreDialect] of Postgres with the errors of
// pgx, for a SQL store whose driver is the database/sql driver of pgx. A fault
// gives a *[pgconn.PgError] with the SQLSTATE code of Postgres, for example
// 40001 for [dokime.FaultConflict]. [dokime.FaultConnLost] gives a
// [*dokime.StoreFaultError] that wraps [io.ErrUnexpectedEOF].
//
// After a fault in a transaction, the later statements of the transaction fail
// with the SQLSTATE code 25P02, as in Postgres. The commit of the transaction
// fails with [github.com/jackc/pgx/v5.ErrTxCommitRollback].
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
		return pgError(codeSerializationFailure,
			"could not serialize access due to concurrent update")
	case dokime.FaultDeadlock:
		return pgError(codeDeadlockDetected, "deadlock detected")
	case dokime.FaultDuplicate:
		e := pgError(codeUniqueViolation,
			fmt.Sprintf("duplicate key value violates unique constraint %q", fc.Constraint))
		e.ConstraintName = fc.Constraint
		if len(fc.Statement.Targets) > 0 {
			e.TableName = fc.Statement.Targets[0]
		}
		return e
	case dokime.FaultReadOnly:
		return pgError(codeReadOnlyTransaction,
			fmt.Sprintf("cannot execute %s in a read-only transaction", fc.Statement.Verb))
	case dokime.FaultTimeout:
		return pgError(codeQueryCanceled, "canceling statement due to statement timeout")
	case dokime.FaultTxAborted:
		if fc.Statement.Verb == "COMMIT" {
			return pgx.ErrTxCommitRollback
		}
		return pgError(codeInFailedTransaction,
			"current transaction is aborted, commands ignored until end of transaction block")
	case dokime.FaultConnLost:
		return nil
	default:
		return nil
	}
}

func pgError(code, msg string) *pgconn.PgError {
	return &pgconn.PgError{Severity: severityError, SeverityUnlocalized: severityError, Code: code, Message: msg}
}
