package dokime

import (
	"errors"
	"strings"
	"testing"

	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/statement"
)

// repairDialect returns a dialect with the abort statement, as Postgres has.
func repairDialect(abort string) StoreDialect {
	return StoreDialect{
		Classify:       statement.Postgres.Classify,
		AbortStatement: func() string { return abort },
	}
}

func newTestRecorder(abort string) *StatementRecorder {
	return &StatementRecorder{label: "db", dialect: repairDialect(abort).withDefaults(), st: &upstreamState{}}
}

func TestStoreConn_GivesTransactionIDs(t *testing.T) {
	ctx := t.Context()
	c := newTestRecorder("").Conn()
	run := func(sql string, err error) uint64 {
		t.Helper()
		op := c.Start(ctx, StatementStart{Statement: statement.Postgres.Classify(statement.Input{Text: sql})})
		op.End(StatementEnd{Err: err})
		return op.call.Tx
	}
	if tx := run("INSERT INTO t VALUES (1)", nil); tx != 0 {
		t.Fatalf("a statement outside a transaction has the transaction %d", tx)
	}
	first := run("BEGIN", nil)
	if first == 0 || run("INSERT INTO t VALUES (1)", nil) != first || run("COMMIT AND CHAIN", nil) != first {
		t.Fatal("the statements of the transaction must have the ID of the BEGIN")
	}
	second := run("UPDATE t SET n = 2", nil)
	if second == 0 || second == first {
		t.Fatalf("COMMIT AND CHAIN must start a new transaction, got %d after %d", second, first)
	}
	if run("ROLLBACK", nil) != second || run("SELECT 1", nil) != 0 {
		t.Fatal("ROLLBACK must end the transaction")
	}
	run("BEGIN", errors.New("failed"))
	if tx := run("SELECT 1", nil); tx != 0 {
		t.Fatalf("a failed BEGIN must not open a transaction, got %d", tx)
	}
	c.SetTx(true)
	if tx := run("SELECT 1", nil); tx == 0 {
		t.Fatal("SetTx(true) must open a transaction")
	}
	c.SetTx(false)
	if tx := run("SELECT 1", nil); tx != 0 {
		t.Fatalf("SetTx(false) must end the transaction, got %d", tx)
	}
}

func TestStatementOp_Repair(t *testing.T) {
	ctx := t.Context()
	for _, tc := range []struct {
		name  string
		abort string
		sql   string
		tx    uint64
		fault Fault
		after bool
		want  string
	}{
		{name: "fault in a transaction", abort: "SELECT 1/0", sql: "UPDATE t SET n = 1", tx: 1, fault: FaultDeadlock, want: "abort SELECT 1/0"},
		{name: "fault after the effect", abort: "SELECT 1/0", sql: "UPDATE t SET n = 1", tx: 1, fault: FaultDeadlock, after: true, want: "abort SELECT 1/0"},
		{name: "no abort statement", sql: "UPDATE t SET n = 1", tx: 1, fault: FaultDeadlock, want: ""},
		{name: "outside a transaction", abort: "SELECT 1/0", sql: "UPDATE t SET n = 1", fault: FaultDeadlock, want: ""},
		{name: "lost connection", abort: "SELECT 1/0", sql: "UPDATE t SET n = 1", tx: 1, fault: FaultConnLost, want: ""},
		{name: "failed COMMIT", sql: "COMMIT", tx: 1, fault: FaultConflict, want: "rollback"},
		{name: "COMMIT after the effect", abort: "SELECT 1/0", sql: "COMMIT", tx: 1, fault: FaultConflict, after: true, want: ""},
		{name: "failed BEGIN", abort: "SELECT 1/0", sql: "BEGIN", tx: 1, fault: FaultConflict, want: ""},
		{name: "no fault", abort: "SELECT 1/0", sql: "UPDATE t SET n = 1", tx: 1, want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			op := newTestRecorder(tc.abort).Start(ctx, StatementStart{
				Statement: statement.Postgres.Classify(statement.Input{Text: tc.sql}), Tx: tc.tx,
			})
			switch {
			case tc.fault != "" && tc.after:
				op.call.Injected, op.call.Fault = true, tc.fault
			case tc.fault != "":
				_ = op.Inject(tc.fault)
			}
			got := ""
			err := op.Repair(TxRepair{
				Abort:    func(stmt string) error { got = "abort " + stmt; return nil },
				Rollback: func() error { got = "rollback"; return nil },
			})
			if err != nil {
				t.Fatalf("Repair: %v", err)
			}
			if got != tc.want {
				t.Errorf("Repair did %q, want %q", got, tc.want)
			}
		})
	}
}

func TestStatementOp_RepairReturnsErrorOfFunction(t *testing.T) {
	st := statement.Postgres.Classify(statement.Input{Text: "UPDATE t SET n = 1"})
	op := newTestRecorder("SELECT 1/0").Start(t.Context(), StatementStart{Statement: st, Tx: 1})
	_ = op.Inject(FaultDeadlock)
	want := errors.New("abort failed")
	if err := op.Repair(TxRepair{Abort: func(string) error { return want }}); !errors.Is(err, want) {
		t.Errorf("Repair = %v, want %v", err, want)
	}
}

func TestStatementOp_RepairWithoutNeededFunctionFailsTest(t *testing.T) {
	for _, tc := range []struct {
		name, abort, sql, want string
	}{
		{name: "abort", abort: "SELECT 1/0", sql: "UPDATE t SET n = 1", want: "TxRepair.Abort"},
		{name: "rollback", sql: "COMMIT", want: "TxRepair.Rollback"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var err error
			failed, output := dokimetest.FailedOutput(func(t *testing.T) {
				rec := newTestRecorder(tc.abort)
				rec.st.t = t
				st := statement.Postgres.Classify(statement.Input{Text: tc.sql})
				op := rec.Start(t.Context(), StatementStart{Statement: st, Tx: 1})
				_ = op.Inject(FaultConflict)
				err = op.Repair(TxRepair{})
			})
			if !failed {
				t.Error("Repair without the needed function must fail the test")
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Repair = %v, want an error with %q", err, tc.want)
			}
			if !strings.Contains(output, tc.want) {
				t.Errorf("output %q does not name %q", output, tc.want)
			}
		})
	}
}

func TestStoreConn_FailedCommitEndsTransaction(t *testing.T) {
	ctx := t.Context()
	c := newTestRecorder("SELECT 1/0").Conn()
	start := func(sql string) *StatementOp {
		return c.Start(ctx, StatementStart{Statement: statement.Postgres.Classify(statement.Input{Text: sql})})
	}
	start("BEGIN").End(StatementEnd{})
	op := start("COMMIT")
	op.End(StatementEnd{Err: op.Inject(FaultConflict)})
	if next := start("SELECT 1"); next.call.Tx != 0 {
		t.Fatalf("a failed COMMIT must end the transaction, got %d", next.call.Tx)
	}
}

func TestStoreConn_ReplacesTxOfStatementStart(t *testing.T) {
	ctx := t.Context()
	c := newTestRecorder("").Conn()
	st := statement.Postgres.Classify(statement.Input{Text: "SELECT 1"})
	if op := c.Start(ctx, StatementStart{Statement: st, Tx: 99}); op.call.Tx != 0 {
		t.Errorf("Start outside a transaction: Tx = %d, want 0", op.call.Tx)
	}
	if op := c.Observe(ctx, StatementStart{Statement: st, Tx: 99}); op.call.Tx != 0 {
		t.Errorf("Observe outside a transaction: Tx = %d, want 0", op.call.Tx)
	}
}
