package mysqlstore

import (
	"fmt"

	"github.com/go-sql-driver/mysql"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/statement"
)

// The error numbers of MySQL for the faults.
const (
	errLockWaitTimeout    = 1205
	errDeadlock           = 1213
	errDuplicateEntry     = 1062
	errReadOnly           = 1290
	errStatementTimeout   = 3024
	sqlStateGeneral       = "HY000"
	sqlStateSerialization = "40001"
	sqlStateIntegrity     = "23000"
)

// Dialect returns the [dokime.StoreDialect] of MySQL. A fault gives the
// application a *[mysql.MySQLError] with the number of MySQL. The numbers
// are 1205 for [dokime.FaultConflict], 1213 for [dokime.FaultDeadlock],
// 1062 for [dokime.FaultDuplicate], 1290 for [dokime.FaultReadOnly], and
// 3024 for [dokime.FaultTimeout]. [dokime.FaultConnLost] gives [mysql.ErrInvalidConn].
//
// A real deadlock in MySQL rolls back the whole transaction. An injected
// [dokime.FaultDeadlock] fails only the statement, so the application must
// roll back the transaction itself.
func Dialect() dokime.StoreDialect {
	d := dialect{}
	return dokime.StoreDialect{Classify: statement.MySQL.Classify, FaultError: d.FaultError}
}

type dialect struct{}

func (dialect) FaultError(fc dokime.FaultContext) error {
	switch fc.Fault {
	case dokime.FaultConflict:
		return mysqlError(errLockWaitTimeout, sqlStateGeneral,
			"Lock wait timeout exceeded; try restarting transaction")
	case dokime.FaultDeadlock:
		return mysqlError(errDeadlock, sqlStateSerialization,
			"Deadlock found when trying to get lock; try restarting transaction")
	case dokime.FaultDuplicate:
		return mysqlError(errDuplicateEntry, sqlStateIntegrity,
			fmt.Sprintf("Duplicate entry for key '%s'", fc.Constraint))
	case dokime.FaultReadOnly:
		return mysqlError(errReadOnly, sqlStateGeneral,
			"The MySQL server is running with the --read-only option so it cannot execute this statement")
	case dokime.FaultTimeout:
		return mysqlError(errStatementTimeout, sqlStateGeneral,
			"Query execution was interrupted, maximum statement execution time exceeded")
	case dokime.FaultConnLost:
		return mysql.ErrInvalidConn
	case dokime.FaultTxAborted:
		return nil
	default:
		return nil
	}
}

func mysqlError(number uint16, state, msg string) *mysql.MySQLError {
	e := &mysql.MySQLError{Number: number, Message: msg}
	copy(e.SQLState[:], state)
	return e
}
