package mysqlstore_test

import (
	"database/sql/driver"
	"errors"
	"testing"

	"github.com/go-sql-driver/mysql"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/x/mysqlstore"
)

func TestDialect_FaultsAreMySQLErrors(t *testing.T) {
	for _, c := range []struct {
		fault  dokime.Fault
		number uint16
	}{
		{dokime.FaultConflict, 1205},
		{dokime.FaultDeadlock, 1213},
		{dokime.FaultDuplicate, 1062},
		{dokime.FaultReadOnly, 1290},
		{dokime.FaultTimeout, 3024},
	} {
		err := mysqlstore.Dialect().FaultError(dokime.FaultContext{Fault: c.fault, Constraint: "uq_code"})
		myErr, ok := errors.AsType[*mysql.MySQLError](err)
		if !ok || myErr.Number != c.number {
			t.Errorf("%s: error %v, want *mysql.MySQLError %d", c.fault, err, c.number)
		}
	}
}

func TestDialect_ConnLostIsNotRetried(t *testing.T) {
	err := mysqlstore.Dialect().FaultError(dokime.FaultContext{Fault: dokime.FaultConnLost})
	if !errors.Is(err, mysql.ErrInvalidConn) || errors.Is(err, driver.ErrBadConn) {
		t.Errorf("error %v, want mysql.ErrInvalidConn and not driver.ErrBadConn", err)
	}
}

func TestDialect_DuplicateNamesConstraint(t *testing.T) {
	err := mysqlstore.Dialect().FaultError(dokime.FaultContext{Fault: dokime.FaultDuplicate, Constraint: "uq_code"})
	if myErr, ok := errors.AsType[*mysql.MySQLError](err); !ok || myErr.Message != "Duplicate entry for key 'uq_code'" {
		t.Errorf("error %v, want the name of the key in the message", err)
	}
}
