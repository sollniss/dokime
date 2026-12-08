package pgxstore

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/statement"
)

// statementLog records the statements of 1 test of a [WithTemplate] store. All
// pools of the test share it: the pool of the top-level test and the pools of
// the sub-sessions.
type statementLog struct {
	// rec is nil until [templateRecordOption] attaches the recorder of the
	// test.
	rec atomic.Pointer[dokime.StatementRecorder]

	mu    sync.Mutex
	conns map[*pgx.Conn]*connStatements
	// gates maps the writer of a connection to its [faultGate].
	gates map[io.Writer]*faultGate
}

// connStatements is the state of 1 connection. The mutex of [statementLog]
// guards it.
type connStatements struct {
	// tx follows the transaction of the application. It is nil until the
	// first statement with a recorder.
	tx *dokime.StoreConn
	// prepared maps the name of a prepared statement to its text.
	prepared map[string]string
}

func newStatementLog() *statementLog {
	return &statementLog{conns: map[*pgx.Conn]*connStatements{}, gates: map[io.Writer]*faultGate{}}
}

// wrapFrontend returns the function for pgconn.Config.BuildFrontend. pgx gives
// the function the stream after the login, so [faultGate] works with TLS.
func (l *statementLog) wrapFrontend(build pgconn.BuildFrontendFunc) pgconn.BuildFrontendFunc {
	return func(r io.Reader, w io.Writer) *pgproto3.Frontend {
		g := &faultGate{r: r, w: w}
		l.mu.Lock()
		l.gates[w] = g
		l.mu.Unlock()
		return build(g, g)
	}
}

// connLocked returns the state of the connection. The caller holds l.mu.
func (l *statementLog) connLocked(conn *pgx.Conn) *connStatements {
	c, ok := l.conns[conn]
	if !ok {
		c = &connStatements{}
		l.conns[conn] = c
	}
	return c
}

// start starts the operation of a statement. It returns nil if the test has no
// recorder. text is the text of the statement or the name of a prepared
// statement. If rules is true, the rules of the store apply to the statement.
func (l *statementLog) start(ctx context.Context, conn *pgx.Conn, text string, rules bool) *dokime.StatementOp {
	rec := l.rec.Load()
	if rec == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	c := l.connLocked(conn)
	if sql, ok := c.prepared[text]; ok {
		text = sql
	}
	st := rec.Dialect().Classify(statement.Input{Text: text})
	st.Text = text
	st.Verb = txVerb(st.Verb)
	if c.tx == nil {
		c.tx = rec.Conn()
	}
	// A string with 2 or more statements can begin a transaction that the
	// statement of the first statement does not show. The server reports it.
	if conn.PgConn().TxStatus() != 'I' {
		c.tx.SetTx(true)
	}
	if !rules {
		return c.tx.Observe(ctx, dokime.StatementStart{Statement: st})
	}
	op := c.tx.Start(ctx, dokime.StatementStart{Statement: st})
	if g, ok := l.gates[conn.PgConn().Conn()]; ok {
		g.pending.Store(&pendingStatement{op: op, status: conn.PgConn().TxStatus()})
	}
	return op
}

// sync clears the transaction of the connection if the server reports that no
// transaction is open. The server reports the status at the end of a call, so
// the status is not valid during a batch.
func (l *statementLog) sync(conn *pgx.Conn) {
	l.mu.Lock()
	defer l.mu.Unlock()
	c, ok := l.conns[conn]
	if !ok || conn.PgConn().TxStatus() != 'I' {
		return
	}
	if c.tx != nil {
		c.tx.SetTx(false)
	}
	if len(c.prepared) == 0 {
		delete(l.conns, conn)
	}
}

// finish clears the statement of a call that ended without a request.
func (l *statementLog) finish(conn *pgx.Conn) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if g, ok := l.gates[conn.PgConn().Conn()]; ok {
		g.pending.Store(nil)
	}
}

func (l *statementLog) prepare(conn *pgx.Conn, name, sql string) {
	if name == "" || name == sql {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	c := l.connLocked(conn)
	if c.prepared == nil {
		c.prepared = map[string]string{}
	}
	c.prepared[name] = sql
}

// statementTracer is the tracer of a pool of a [WithTemplate] store. It reports
// each call to the [statementLog]. The embedded [appTracer] calls the tracer of
// the application for each trace.
//
// A tracer cannot change or fail a statement, so a [faultGate] applies the
// rules. For a string with 2 or more statements, pgx has 1 trace, so the log has
// 1 call. A rule also sees only that call. A rule does not apply to a [pgx.Batch]
// or to CopyFrom.
type statementTracer struct {
	*appTracer

	log *statementLog
}

var (
	_ pgx.QueryTracer    = (*statementTracer)(nil)
	_ pgx.BatchTracer    = (*statementTracer)(nil)
	_ pgx.CopyFromTracer = (*statementTracer)(nil)
	_ pgx.PrepareTracer  = (*statementTracer)(nil)
)

var errNoStatementTracer = errors.New("pgxstore: the pool of the test has no statement tracer")

// opKey holds the operation of a call in the context of the call.
type opKey struct{}

func withOp(ctx context.Context, op *dokime.StatementOp) context.Context {
	if op == nil {
		return ctx
	}
	return context.WithValue(ctx, opKey{}, op)
}

func endOp(ctx context.Context, tag string, err error) {
	op, ok := ctx.Value(opKey{}).(*dokime.StatementOp)
	if !ok {
		return
	}
	end := dokime.StatementEnd{Err: err}
	if err == nil {
		end.Rows, end.RowsKnown = rowsOf(tag)
	}
	op.End(end)
}

func (tr *statementTracer) TraceQueryStart(
	ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData,
) context.Context {
	ctx = tr.appTracer.TraceQueryStart(ctx, conn, data)
	return withOp(ctx, tr.log.start(ctx, conn, data.SQL, true))
}

func (tr *statementTracer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	endOp(ctx, data.CommandTag.String(), data.Err)
	tr.log.finish(conn)
	tr.log.sync(conn)
	tr.appTracer.TraceQueryEnd(ctx, conn, data)
}

func (tr *statementTracer) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	if op := tr.log.start(ctx, conn, data.SQL, false); op != nil {
		endOp(withOp(ctx, op), data.CommandTag.String(), data.Err)
	}
	tr.appTracer.TraceBatchQuery(ctx, conn, data)
}

func (tr *statementTracer) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	tr.log.sync(conn)
	tr.appTracer.TraceBatchEnd(ctx, conn, data)
}

func (tr *statementTracer) TraceCopyFromStart(
	ctx context.Context, conn *pgx.Conn, data pgx.TraceCopyFromStartData,
) context.Context {
	ctx = tr.appTracer.TraceCopyFromStart(ctx, conn, data)
	columns := make([]string, len(data.ColumnNames))
	for i, name := range data.ColumnNames {
		columns[i] = pgx.Identifier{name}.Sanitize()
	}
	text := "COPY " + data.TableName.Sanitize() + " (" + strings.Join(columns, ", ") + ") FROM STDIN"
	return withOp(ctx, tr.log.start(ctx, conn, text, false))
}

func (tr *statementTracer) TraceCopyFromEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceCopyFromEndData) {
	endOp(ctx, data.CommandTag.String(), data.Err)
	tr.appTracer.TraceCopyFromEnd(ctx, conn, data)
}

func (tr *statementTracer) TracePrepareStart(
	ctx context.Context, conn *pgx.Conn, data pgx.TracePrepareStartData,
) context.Context {
	tr.log.prepare(conn, data.Name, data.SQL)
	return tr.appTracer.TracePrepareStart(ctx, conn, data)
}

// templateRecordOption connects the recorder of the test to the log of its pools.
func templateRecordOption() dokime.StoreOption {
	return dokime.WithStatementRecorder(
		Dialect(),
		func(_ *testing.T, c *dokime.StoreRecorderContext, pool *pgxpool.Pool) error {
			tr, ok := pool.Config().ConnConfig.Tracer.(*statementTracer)
			if !ok {
				return errNoStatementTracer
			}
			tr.log.rec.Store(c.Recorder())
			return nil
		},
	)
}

// The verbs of the statements that control a transaction.
const (
	tagBegin    = "BEGIN"
	tagCommit   = "COMMIT"
	tagRollback = "ROLLBACK"
)

// txVerb changes START to BEGIN, END to COMMIT, and ABORT to ROLLBACK, because
// these verbs do the same in Postgres.
func txVerb(verb string) string {
	switch verb {
	case "START":
		return tagBegin
	case "END":
		return tagCommit
	case "ABORT":
		return tagRollback
	default:
		return verb
	}
}

// rowsOf returns the number of rows in a command tag of the server. ok is false
// for a command without a row count.
func rowsOf(tag string) (rows int64, ok bool) {
	ct := pgconn.NewCommandTag(tag)
	switch {
	case ct.Insert(), ct.Update(), ct.Delete(), ct.Select():
		return ct.RowsAffected(), true
	case strings.HasPrefix(tag, "MERGE "), strings.HasPrefix(tag, "COPY "), strings.HasPrefix(tag, "FETCH "):
		return ct.RowsAffected(), true
	default:
		return 0, false
	}
}
