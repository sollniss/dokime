// This file contains the rules of [StoreHandle.On] and the faults that the
// rules inject.

package dokime

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/sollniss/dokime/internal/engine"
	"github.com/sollniss/dokime/statement"
)

// StoreRule changes the result of the statements that match a pattern.
// [StoreHandle.On] creates it. The pattern has the form of
// [StoreCallSet]. Give the rule an action:
//
//   - [StoreRule.Fail] and [StoreRule.FailDuplicate] inject a [Fault].
//   - [StoreRule.ReturnError] returns an error of your own.
//   - [StoreRule.Delay] lets the statement wait. It can also come before an
//     error.
//
// By default, the statement does not run when the rule fails it. With
// [StoreRule.AfterEffect], the statement runs first, as for a COMMIT whose
// answer does not arrive.
//
// Among the rules, the recorder tries the newest rule first. Only 1 rule
// applies to a statement.
type StoreRule struct {
	store storeKey
	// m is the matcher of a pattern, or nil for a rule of
	// [StoreHandle.OnMatching]. [StoreRule.custom] is the matcher of such a rule.
	m      *storeMatcher
	custom CallMatcher
	// owner is the ID of the session that added the rule.
	owner string

	mu         sync.Mutex
	fault      Fault
	constraint string
	err        error
	delay      time.Duration
	after      bool
	// skip is the number of statements that match before the rule applies.
	skip int
	seen int
	// limit is the maximum number of statements that the rule changes, or 0
	// for no limit.
	limit int
	used  int
}

// Fail injects the fault. The [StoreDialect] of the store creates the error.
func (r *StoreRule) Fail(f Fault) *StoreRule {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fault, r.err = f, nil
	return r
}

// FailDuplicate injects a [FaultDuplicate] for the constraint with the name.
func (r *StoreRule) FailDuplicate(constraint string) *StoreRule {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fault, r.constraint, r.err = FaultDuplicate, constraint, nil
	return r
}

// ReturnError returns err to the application. Use it for an error that no
// [Fault] describes.
func (r *StoreRule) ReturnError(err error) *StoreRule {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.err, r.fault = err, ""
	return r
}

// Delay waits for d before the statement runs. Inside a bubble, the wait uses
// the fake clock. If the context of the statement ends during the wait, the
// statement does not run. The application then gets the error of the context.
func (r *StoreRule) Delay(d time.Duration) *StoreRule {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.delay = d
	return r
}

// AfterEffect runs the statement before the rule gives its error. The
// application gets the error, but the statement changed the store. If the
// statement itself fails, the application gets that error.
func (r *StoreRule) AfterEffect() *StoreRule {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.after = true
	return r
}

// Skip lets the next n statements that match go through without a change. The
// rule applies from the statement after them. Use it to fail only a retry.
//
// If n is negative, Skip panics.
func (r *StoreRule) Skip(n int) *StoreRule {
	if n < 0 {
		panic(fmt.Sprintf("dokime: store rule: Skip: n must not be negative, got %d", n))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.skip = n
	return r
}

// Times limits the rule to the next n statements that it changes. Later
// statements go through without a change. If n is less than 1, Times panics.
func (r *StoreRule) Times(n int) *StoreRule {
	if n <= 0 {
		panic(fmt.Sprintf("dokime: store rule: Times: n must be positive, got %d", n))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.limit = n
	return r
}

// matcher returns the matcher of the rule for failure messages.
func (r *StoreRule) matcher() CallMatcher {
	if r.m != nil {
		return r.m
	}
	return r.custom
}

// claim reports whether the rule applies to 1 more statement. claim also
// returns the action and counts the statement toward [StoreRule.Skip] and
// [StoreRule.Times].
func (r *StoreRule) claim() (storeRuleAction, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seen++
	if r.seen <= r.skip {
		return storeRuleAction{}, false
	}
	if r.limit > 0 && r.used >= r.limit {
		return storeRuleAction{}, false
	}
	r.used++
	return storeRuleAction{
		fault: r.fault, constraint: r.constraint, err: r.err, delay: r.delay, after: r.after,
	}, true
}

type storeRuleAction struct {
	fault      Fault
	constraint string
	err        error
	delay      time.Duration
	after      bool
}

// Fault is a failure of a store that a [StoreRule] injects. The faults are
// the same for every store. The [StoreDialect] of the store creates the error
// that the driver of the store returns for the fault.
type Fault string

// The faults that a [StoreRule] can inject.
const (
	// FaultConflict is a serialization failure. The application must retry the
	// transaction. In Postgres, the code is 40001.
	FaultConflict Fault = "conflict"
	// FaultDeadlock is a deadlock. The database ended the transaction of the
	// application.
	FaultDeadlock Fault = "deadlock"
	// FaultDuplicate is the error of a unique constraint.
	// [StoreRule.FailDuplicate] sets the name of the constraint.
	FaultDuplicate Fault = "duplicate"
	// FaultConnLost is a lost connection.
	FaultConnLost Fault = "conn-lost"
	// FaultTimeout is a statement that ran out of time.
	FaultTimeout Fault = "timeout"
	// FaultReadOnly is a write to a store that accepts only reads.
	FaultReadOnly Fault = "read-only"
	// FaultTxAborted is a statement in a transaction that an earlier error
	// aborted. Only a rule with this fault injects it. After an injected
	// fault, the later statements get the errors of the store itself. See
	// [StoreDialect.AbortStatement].
	FaultTxAborted Fault = "tx-aborted"
)

// allFaults are the faults that a [StoreRule] can inject.
var allFaults = []Fault{ //nolint:gochecknoglobals // A constant list.
	FaultConflict, FaultDeadlock, FaultDuplicate, FaultConnLost, FaultTimeout, FaultReadOnly, FaultTxAborted,
}

// FaultContext describes 1 injected fault. A [StoreDialect] receives it.
type FaultContext struct {
	Fault Fault
	// Statement is the statement that fails.
	Statement statement.Statement
	// Constraint is the name of the constraint of a [FaultDuplicate], or "".
	Constraint string
}

// StoreFaultError is the error of an injected fault if the [StoreDialect]
// gives no error of its own. For [FaultTimeout], it wraps
// [context.DeadlineExceeded]. For [FaultConnLost], it wraps
// [io.ErrUnexpectedEOF].
//
// Message is the message of the database for the fault, for example
// "UNIQUE constraint failed: users.email" on SQLite, or "". The error text
// ends with it. So an application that checks the text of the error of its
// database handles the fault as a real one.
type StoreFaultError struct {
	FaultContext

	Message string
}

// Error returns the fault and the statement, then Message or the constraint.
func (e *StoreFaultError) Error() string {
	msg := fmt.Sprintf("dokime: injected %s fault on %s", e.Fault, describeStatement(e.Statement))
	switch {
	case e.Message != "":
		msg += ": " + e.Message
	case e.Constraint != "":
		msg += " (constraint " + e.Constraint + ")"
	}
	return msg
}

// Unwrap returns the standard error of the fault, or nil.
func (e *StoreFaultError) Unwrap() error {
	switch e.Fault { //nolint:exhaustive // The other faults have no standard error.
	case FaultTimeout:
		return context.DeadlineExceeded
	case FaultConnLost:
		return io.ErrUnexpectedEOF
	default:
		return nil
	}
}

// StoreDialect is the part of a store adapter that knows the store. It
// creates the [statement.Statement] of each operation, and the error of each
// [Fault]. A store adapter returns a StoreDialect with the functions of its
// store. To change 1 part of the dialect of an adapter, change that field of
// a copy. A nil field always means the default behavior.
type StoreDialect struct {
	// Classify creates the [statement.Statement] of an operation of the
	// application. Classify must not be nil. For SQL, use the Classify
	// method of a [statement.SQLDialect], for example
	// statement.Postgres.Classify.
	Classify func(in statement.Input) statement.Statement
	// FaultError returns the error that the driver of the store returns for
	// the fault. Return the type that the application checks, for example
	// *pgconn.PgError for pgx. If FaultError is nil or returns nil, the error
	// is a [*StoreFaultError].
	FaultError func(fc FaultContext) error
	// AbortStatement returns a statement that fails on the store and aborts
	// the open transaction, as an error does in Postgres. After an injected
	// fault in a transaction, the adapter sends this statement, so the store
	// rejects the later statements itself. If an error does not abort a
	// transaction of the store, as in MySQL and Redis, AbortStatement is nil or
	// returns "".
	AbortStatement func() string
}

// withDefaults returns a copy of the dialect with a default function for each
// nil field. [WithDialect] and [WithStatementRecorder] store the dialect with
// withDefaults, so this package and the adapters can call each field of a
// stored dialect.
func (d StoreDialect) withDefaults() StoreDialect {
	if d.FaultError == nil {
		d.FaultError = func(FaultContext) error { return nil }
	}
	if d.AbortStatement == nil {
		d.AbortStatement = func() string { return "" }
	}
	return d
}

// WithDialect sets the [StoreDialect] of a store that records statements.
// Without WithDialect, the store of the sqlstore package finds the SQL dialect
// from the driver. It selects one of these dialects:
//
//   - [statement.Postgres]
//   - [statement.MySQL]
//   - [statement.SQLite]
//   - [statement.GenericSQL]
//
// On Postgres, it also aborts a transaction after
// an injected fault. That default dialect gives a [*StoreFaultError] for each
// fault. For the errors of the drivers, use the dialect from x/pgxstore or
// x/mysqlstore.
//
// If the store does not record statements, the environment returns an error.
// If the dialect returns [driver.ErrBadConn] for a fault, the environment also
// returns an error. database/sql retries a statement after
// that error on a new connection, so the application never sees the fault.
func WithDialect(d StoreDialect) StoreOption {
	return StoreOptionFunc(func(sc *StoreConfig) error {
		if d.Classify == nil {
			return errors.New("dokime: WithDialect: the Classify function of the dialect must not be nil")
		}
		d = d.withDefaults()
		for _, f := range allFaults {
			if err := d.FaultError(FaultContext{Fault: f}); errors.Is(err, driver.ErrBadConn) {
				return fmt.Errorf(
					"dokime: WithDialect: the dialect returns driver.ErrBadConn for %s. "+
						"database/sql retries the statement after this error, so the application "+
						"never sees the fault. Return the error of a broken connection, "+
						"for example io.ErrUnexpectedEOF", f)
			}
		}
		if err := sc.claim(engine.SettingDialect, "WithDialect"); err != nil {
			return err
		}
		sc.cfg.dialect = &d
		return nil
	})
}
