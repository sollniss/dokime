// This file contains the recorder of the statements of a store. A store adapter
// connects the recorder to its store with [WithStatementRecorder].

package dokime

import (
	"context"
	"errors"
	"fmt"
	"runtime/trace"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sollniss/dokime/internal/engine"
	"github.com/sollniss/dokime/statement"
)

// WithStatementRecorder lets a store record its statements. For each top-level
// test, connect receives a [StatementRecorder] for the store value of the
// test, in its [StoreRecorderContext]. The adapter then reports each operation
// of the application to the recorder.
//
// The dialect is the default [StoreDialect] of the store. A [WithDialect]
// option of the store replaces it. The connect function receives the test, a
// [StoreRecorderContext], and the store value of the test. If connect returns
// an error, the test fails and stops.
func WithStatementRecorder[S any](
	dialect StoreDialect,
	connect func(t *testing.T, c *StoreRecorderContext, store S) error,
) StoreOption {
	return StoreOptionFunc(func(sc *StoreConfig) error {
		if _, err := typedConfig[S](sc, "WithStatementRecorder"); err != nil {
			return err
		}
		if dialect.Classify == nil || connect == nil {
			return errors.New("dokime: WithStatementRecorder: the Classify function of the dialect " +
				"and connect must not be nil")
		}
		if err := sc.claim(engine.SettingRecorder, "WithStatementRecorder"); err != nil {
			return err
		}
		sc.cfg.tap = &storeTapConfig{
			defaultDialect: dialect.withDefaults(),
			attach: func(t *testing.T, c *StoreRecorderContext, ref any) error {
				store, ok := ref.(S)
				if !ok {
					return fmt.Errorf("the store value is %T, not %s", ref, sc.storeType)
				}
				return connect(t, c, store)
			},
		}
		return nil
	})
}

// storeTapConfig is the part of a registered store that records statements.
type storeTapConfig struct {
	// dialect is the dialect from [WithDialect]. If it is nil, the store uses
	// defaultDialect. Both dialects have the defaults of
	// [StoreDialect.withDefaults], so every field is non-nil.
	dialect        *StoreDialect
	defaultDialect StoreDialect
	attach         func(t *testing.T, c *StoreRecorderContext, ref any) error
}

// attachStoreTaps connects a recorder to each store of the session that
// records statements. The call log must exist.
func attachStoreTaps(core *Core) {
	core.t.Helper()
	for _, key := range core.storeOrder {
		rs := core.stores[key]
		if rs.tap == nil {
			continue
		}
		d := rs.tap.defaultDialect
		if rs.tap.dialect != nil {
			d = *rs.tap.dialect
		}
		rec := &StatementRecorder{label: storeLabel(key), key: key, dialect: d, st: core.upstreams}
		c := &StoreRecorderContext{t: core.t.T, name: key.name, rec: rec}
		if err := rs.tap.attach(core.t.T, c, rs.ref); err != nil {
			core.t.Fatalf("dokime: record statements of store %s: %v", rec.label, err)
		}
	}
}

// StatementRecorder records the statements of 1 store in 1 top-level test and
// applies the rules of [StoreHandle.On] to them. Sub-sessions share the recorder.
// Any goroutine can use it.
//
// For each operation of the application, the adapter calls
// [StatementRecorder.Start] and then the methods of the [StatementOp] in this
// order:
//
//	op := rec.Start(ctx, dokime.StatementStart{
//		Statement: st, Tx: tx, Args: args,
//	})
//	if err := op.Before(); err != nil {
//		// Do not run the operation.
//		op.End(dokime.StatementEnd{Err: err})
//		return err
//	}
//	rows, err := run()
//	if err == nil {
//		err = op.After()
//	}
//	op.End(dokime.StatementEnd{
//		Rows: rows, RowsKnown: true, Err: err,
//	})
//	return err
type StatementRecorder struct {
	label   string
	key     storeKey
	dialect StoreDialect
	st      *upstreamState
	// txSeq gives the IDs of the transactions of the connections from
	// [StatementRecorder.Conn].
	txSeq atomic.Uint64
}

// Conn returns the tracker of a new connection of the store.
func (r *StatementRecorder) Conn() *StoreConn { return &StoreConn{rec: r} }

// Dialect returns the dialect of the store. All fields of the result are
// non-nil. For a nil field of the dialect of [WithDialect], the result holds a
// function with the default behavior.
func (r *StatementRecorder) Dialect() StoreDialect { return r.dialect }

// StatementStart describes 1 operation of the application on a store, at its
// start. [StatementRecorder.Start] and [StoreConn.Start] receive it.
type StatementStart struct {
	// Statement is the operation in the terms that all stores share.
	Statement statement.Statement
	// Args are the arguments of the statement.
	Args []any
	// Tx is the ID of the transaction of the application, or 0 outside a
	// transaction. A [StoreConn] replaces Tx with the ID of the transaction of
	// its connection.
	Tx uint64
}

// Start starts 1 operation of the application and finds the rule that applies
// to it. ctx is the context of the operation in the application. If ctx comes
// from [ContextWithoutStoreCalls], the recorder does not record the operation.
func (r *StatementRecorder) Start(ctx context.Context, s StatementStart) *StatementOp {
	op := r.newOp(ctx, s)
	if engine.Untracked(ctx) {
		op.untracked = true
		return op
	}
	op.rule, op.action, op.matched = r.st.matchStoreRule(ctx, r.key, &op.call.Statement, func() *Call {
		c := r.callOf(ctx, op.call, nil)
		return &c
	})
	return op
}

// Observe starts 1 operation of the application, as [StatementRecorder.Start]
// does, but no rule applies to it. An adapter uses Observe for an operation
// that a rule cannot change.
func (r *StatementRecorder) Observe(ctx context.Context, s StatementStart) *StatementOp {
	op := r.newOp(ctx, s)
	op.untracked = engine.Untracked(ctx)
	return op
}

func (r *StatementRecorder) newOp(ctx context.Context, s StatementStart) *StatementOp {
	rec := &statementRecord{call: StoreCall{Statement: s.Statement, Args: s.Args, Tx: s.Tx, Rows: -1}}
	rec.op = StatementOp{rec: r, ctx: ctx, call: &rec.call, log: &rec.log}
	//nolint:fatcontext // Each operation gets a new child context. The code has no loop.
	rec.op.taskCtx, rec.op.task = startStatementTask(ctx, r.label, &rec.call.Statement, s.Args)
	return &rec.op
}

func (r *StatementRecorder) faultError(fc FaultContext) error {
	if err := r.dialect.FaultError(fc); err != nil {
		return err
	}
	return &StoreFaultError{FaultContext: fc}
}

// record fills c with the call and adds it to the call log.
func (r *StatementRecorder) record(ctx context.Context, c *Call, call *StoreCall, err error) {
	*c = r.callOf(ctx, call, err)
	r.st.record(c)
}

// callOf returns the entry of the call log for the statement.
func (r *StatementRecorder) callOf(ctx context.Context, call *StoreCall, err error) Call {
	target := r.label
	if len(call.Statement.Targets) > 0 {
		target = call.Statement.Targets[0]
	}
	c := Call{
		Upstream: r.label,
		Target:   target,
		Op:       call.Statement.Verb,
		Route:    describeStatement(call.Statement),
		Err:      err,
		Exchange: call,
		store:    r.key,
	}
	c.span, _ = engine.SpanIDFromContext(ctx)
	c.session, _ = coreFromContext(ctx)
	return c
}

// statementRecord holds the values of 1 operation in 1 allocation.
type statementRecord struct {
	op   StatementOp
	call StoreCall
	log  Call
}

// StatementOp is 1 operation of the application on a store.
// [StatementRecorder.Start] returns it. Only 1 goroutine can use it.
type StatementOp struct {
	rec  *StatementRecorder
	ctx  context.Context //nolint:containedctx // The operation keeps the context of the application until End.
	call *StoreCall
	// log is the entry of the call log. The entry keeps the operation alive,
	// so End clears the context of the operation.
	log       *Call
	untracked bool
	rule      *StoreRule
	action    storeRuleAction
	matched   bool
	ended     bool
	// failedBefore is true if a fault failed the operation before the operation
	// ran.
	failedBefore bool
	// conn is the connection of the operation from [StoreConn], or nil.
	conn *StoreConn
	// beganTx is true if the operation opened the transaction of its
	// connection.
	beganTx bool
	// task is the task of the operation in the execution trace. taskCtx holds
	// the task. If no trace ran when the operation started, both are nil.
	task    *trace.Task
	taskCtx context.Context //nolint:containedctx // The operation logs its result into the task at End.
}

// Before waits for the delay of the rule and returns the error of a rule that
// fails the operation before its effect. If Before returns an error, the
// adapter must not run the operation. If the context ends during the delay,
// Before returns the error of the context.
func (op *StatementOp) Before() error {
	if !op.matched {
		return nil
	}
	if op.action.delay > 0 {
		if err := sleepContext(op.ctx, op.action.delay); err != nil {
			return err
		}
	}
	if op.action.after {
		return nil
	}
	err := op.inject()
	op.failedBefore = err != nil
	return err
}

// FailsAfter reports whether [StatementOp.After] returns an error. An adapter
// that streams the result to the application uses it. If FailsAfter is true,
// the adapter runs the operation but keeps its result from the application.
func (op *StatementOp) FailsAfter() bool {
	return op.matched && op.action.after && op.hasError()
}

// After returns the error of a rule that fails the operation after its
// effect, or nil. Call After only if the operation ran without an error.
func (op *StatementOp) After() error {
	if !op.FailsAfter() {
		return nil
	}
	return op.inject()
}

// Fault returns the fault that a rule injected into the operation, or "".
func (op *StatementOp) Fault() Fault { return op.call.Fault }

// Injected reports whether a rule gave the error of the operation: a fault, or
// the error of [StoreRule.ReturnError].
func (op *StatementOp) Injected() bool { return op.call.Injected }

// Inject marks the operation as failed with the fault and returns the error of
// the fault from the dialect. An adapter uses it for a fault that the adapter
// adds itself, for example [FaultTxAborted] after an earlier fault.
func (op *StatementOp) Inject(f Fault) error {
	op.call.Injected, op.call.Fault = true, f
	op.failedBefore = true
	return op.rec.faultError(FaultContext{Fault: f, Statement: op.call.Statement})
}

// StatementEnd describes 1 operation of the application on a store, at its
// end. [StatementOp.End] receives it.
type StatementEnd struct {
	// Rows is the number of rows that the operation changed or returned.
	// Rows is valid only if RowsKnown is true.
	Rows int64
	// RowsKnown reports whether the store reported the number of rows.
	RowsKnown bool
	// Err is the error that the application got, or nil.
	Err error
}

// End records the operation with the values of e. Only the first call has an
// effect.
func (op *StatementOp) End(e StatementEnd) {
	rows := int64(-1)
	if e.RowsKnown {
		rows = e.Rows
	}
	if op.conn != nil {
		op.conn.end(op, e.Err)
	}
	// The trace also shows the operations that the recorder does not record.
	if op.task != nil {
		endStatementTask(op.taskCtx, op.task, op.call, rows, e.Err)
		op.task, op.taskCtx = nil, nil
	}
	if op.ended || op.untracked {
		return
	}
	op.ended = true
	op.call.Rows = rows
	op.rec.record(op.ctx, op.log, op.call, e.Err)
	op.ctx = nil
}

// Repair gives the transaction on the store the state after the injected error
// of the operation. It calls the function of r for the work that the store
// needs, or no function. Call Repair after Before or After returned the error
// of a rule, or after Inject. A lost connection needs no work, because the
// adapter closes the connection.
//
// Repair returns the error of the function. If the work needs a function that
// r does not have, Repair fails the test and returns an error.
func (op *StatementOp) Repair(r TxRepair) error {
	switch op.repairWork() {
	case repairAbort:
		if r.Abort == nil {
			return op.missingRepair("Abort")
		}
		return r.Abort(op.rec.dialect.AbortStatement())
	case repairRollback:
		if r.Rollback == nil {
			return op.missingRepair("Rollback")
		}
		return r.Rollback()
	case repairNone:
	}
	return nil
}

// repairWork returns the work that the store needs after the operation.
func (op *StatementOp) repairWork() repairWork {
	c := op.call
	switch {
	case !c.Injected || c.Fault == FaultConnLost || c.Tx == 0 || c.Statement.TxEffect == statement.TxBegin:
		return repairNone
	case c.Statement.TxEffect.Ends():
		if op.failedBefore {
			return repairRollback
		}
		return repairNone
	case op.rec.dialect.AbortStatement() == "":
		return repairNone
	default:
		return repairAbort
	}
}

// missingRepair fails the test because the adapter has no function for the
// work. It returns the error.
func (op *StatementOp) missingRepair(field string) error {
	err := fmt.Errorf(
		"dokime: store %q needs the repair %s after the injected error of %q, but the adapter gave no TxRepair.%s",
		op.rec.label, field, op.call.Statement.Text, field,
	)
	if t := op.rec.st.activeT(); t != nil {
		t.Errorf("%v", err)
	}
	return err
}

func (op *StatementOp) hasError() bool {
	return op.action.err != nil || op.action.fault != "" || op.action.delay == 0
}

// inject returns the error of the rule and marks the call as injected. A rule
// with only a delay returns nil.
func (op *StatementOp) inject() error {
	if !op.hasError() {
		return nil
	}
	op.call.Injected = true
	switch {
	case op.action.err != nil:
		return op.action.err
	case op.action.fault != "":
		op.call.Fault = op.action.fault
		return op.rec.faultError(FaultContext{
			Fault: op.action.fault, Statement: op.call.Statement, Constraint: op.action.constraint,
		})
	default:
		return fmt.Errorf(
			"dokime: store rule %q has no action; call Fail, FailDuplicate, ReturnError, or Delay on it",
			op.rule.matcher().String(),
		)
	}
}

// TxRepair holds the functions with which an adapter repairs the transaction
// on the store after an injected fault. The fault happens only in the test
// process, so the store does not know it. Without a repair, the transaction on
// the store continues as if the statement ran without an error.
// [StatementOp.Repair] calls the function for the work that the store needs.
//
// Each store with transactions needs Rollback. Only a store that aborts the
// transaction after an error needs Abort. So an adapter for a store such
// as MySQL or Redis can leave Abort nil. If [WithDialect] then gives the store
// a dialect with an abort statement, Repair fails the test.
//
// For example, an adapter that wraps the [database/sql.Tx] of the application
// repairs the transaction so:
//
//	if ruleErr := op.Before(); ruleErr != nil {
//		_ = op.Repair(dokime.TxRepair{
//			Abort: func(stmt string) error {
//				// stmt fails on purpose.
//				_, err := tx.ExecContext(ctx, stmt)
//				if errors.Is(err, sql.ErrConnDone) {
//					return err
//				}
//				return nil
//			},
//			Rollback: func() error {
//				return tx.Rollback()
//			},
//		})
//		op.End(dokime.StatementEnd{Err: ruleErr})
//		return ruleErr
//	}
type TxRepair struct {
	// Abort aborts the open transaction on the store. Repair calls Abort after
	// a fault in a statement of a transaction, for example an UPDATE. The
	// argument is the statement of [StoreDialect.AbortStatement], for example
	// "SELECT 1/0" for Postgres. Abort runs it in the transaction. The
	// statement fails, so the store rejects the later statements of the
	// transaction, as after a real error.
	//
	// The application gets the error of the fault and never the error of the
	// statement. So Abort returns only an error that kept the statement from
	// the store, for example a lost connection. Repair never calls Abort for a
	// dialect without an abort statement.
	Abort func(stmt string) error
	// Rollback ends the open transaction on the store. Repair calls Rollback
	// after a fault that stopped a COMMIT or a ROLLBACK before it ran. On the
	// store, a failed COMMIT ends the transaction, so the application starts a
	// new one. But the store did not get the COMMIT, so its transaction is
	// still open.
	Rollback func() error
}

// repairWork is the work that the store needs after an injected fault.
type repairWork int

const (
	repairNone repairWork = iota
	repairAbort
	repairRollback
)

// sleepContext waits for d or for the end of ctx. Inside a bubble, the timer
// uses the fake clock.
func sleepContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// StoreConn follows the transaction of the application on 1 connection of a
// store. An adapter that does not know the transactions of the application
// gets a StoreConn for each connection with [StatementRecorder.Conn]. The
// StoreConn then gives each operation the ID of its transaction from the
// [statement.TxEffect] of its statement. Any goroutine can use it.
type StoreConn struct {
	rec *StatementRecorder

	mu sync.Mutex
	tx uint64
}

// Start starts 1 operation on the connection, as [StatementRecorder.Start]
// does. The operation gets the ID of the open transaction of the connection.
// A statement that begins a transaction gets the ID of the new transaction.
func (c *StoreConn) Start(ctx context.Context, s StatementStart) *StatementOp {
	var began bool
	s.Tx, began = c.begin(s.Statement)
	op := c.rec.Start(ctx, s)
	op.conn, op.beganTx = c, began
	return op
}

// Observe starts 1 operation on the connection that no rule applies to, as
// [StatementRecorder.Observe] does.
func (c *StoreConn) Observe(ctx context.Context, s StatementStart) *StatementOp {
	var began bool
	s.Tx, began = c.begin(s.Statement)
	op := c.rec.Observe(ctx, s)
	op.conn, op.beganTx = c, began
	return op
}

// SetTx sets whether the connection has an open transaction. If the store
// reports the status, an adapter calls SetTx.
func (c *StoreConn) SetTx(open bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case !open:
		c.tx = 0
	case c.tx == 0:
		c.tx = c.rec.txSeq.Add(1)
	}
}

func (c *StoreConn) begin(st statement.Statement) (uint64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.tx == 0 && st.TxEffect == statement.TxBegin {
		c.tx = c.rec.txSeq.Add(1)
		return c.tx, true
	}
	return c.tx, false
}

// end updates the transaction of the connection after the operation.
func (c *StoreConn) end(op *StatementOp, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := op.call.Statement
	switch {
	case st.TxEffect == statement.TxBegin && err != nil && op.beganTx:
		c.tx = 0
	case st.TxEffect.Ends() && st.TxChain && err == nil:
		c.tx = c.rec.txSeq.Add(1)
	case st.TxEffect.Ends(), op.repairWork() == repairRollback:
		c.tx = 0
	}
}
