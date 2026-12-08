package pgxstore

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"sync/atomic"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/sollniss/dokime"
)

// This file contains the part of a [WithTemplate] store that applies the rules
// of [dokime.StoreHandle.On]. A tracer of pgx can only see a statement, so the
// store also wraps the reader and the writer of the [pgproto3.Frontend] of each
// connection. Without a rule for the statement, all bytes go through as they are.
// The wrapper reads only the type and the length of the messages, not the SQL.

const (
	rollbackSQL = "ROLLBACK"

	msgQuery         = 'Q'
	msgExecute       = 'E'
	msgError         = 'E'
	msgReady         = 'Z'
	msgNotice        = 'N'
	msgNotification  = 'A'
	msgParameter     = 'S'
	msgHeaderLen     = 5
	txStatusInTx     = 'T'
	gateReadChunkLen = 4096
)

// pendingStatement is the statement of the call that runs on a connection.
type pendingStatement struct {
	op *dokime.StatementOp
	// status is the transaction status before the statement.
	status byte
}

type gateMode int

const (
	// gatePass lets all bytes through as they are.
	gatePass gateMode = iota
	// gateReplace discards the response up to the ReadyForQuery message and
	// answers with the error of the rule.
	gateReplace
	// gateAfter keeps the response of a statement that ran. After the
	// ReadyForQuery message, it answers with the error of the rule. If the
	// server reported an error, it answers with the response.
	gateAfter
)

// faultGate wraps the stream of 1 connection. A connection of pgx runs 1 call
// at a time on 1 goroutine. After the end of a context, pgx closes the
// connection on another goroutine. That goroutine writes a Terminate message
// while the next call of the application sets pending. So pending is atomic,
// and only a request that runs a statement reads it. The other fields belong
// to the goroutine of the call.
type faultGate struct {
	r io.Reader
	w io.Writer

	// pending is the statement of the call, or nil. The first request of the
	// call that runs a statement takes it.
	pending atomic.Pointer[pendingStatement]

	mode gateMode
	op   *dokime.StatementOp
	// fault is the error of the rule. In gateAfter mode, it is nil until the
	// server finished the statement.
	fault error
	// in holds the bytes of the server that faultGate did not read yet. held
	// holds the response in gateAfter mode. out holds the bytes for pgx.
	in, held, out []byte
	serverError   bool
	readErr       error
}

// hasStatement reports whether the request runs a statement. A request can
// only prepare a statement, as pgx does for a statement cache.
func hasStatement(p []byte) bool {
	for len(p) >= msgHeaderLen {
		if p[0] == msgQuery || p[0] == msgExecute {
			return true
		}
		next := 1 + int(binary.BigEndian.Uint32(p[1:]))
		if next > len(p) {
			return false
		}
		p = p[next:]
	}
	return false
}

// Write sends a request of pgx. pgx writes each request in 1 call.
func (g *faultGate) Write(p []byte) (int, error) {
	if !hasStatement(p) {
		return g.w.Write(p)
	}
	pen := g.pending.Swap(nil)
	if pen == nil {
		return g.w.Write(p)
	}
	if err := pen.op.Before(); err != nil {
		return g.failBefore(p, pen, err)
	}
	if pen.op.FailsAfter() {
		g.mode, g.op, g.held, g.serverError = gateAfter, pen.op, g.held[:0], false
	}
	return g.w.Write(p)
}

// Read gives pgx the response of the server.
func (g *faultGate) Read(p []byte) (int, error) {
	for {
		if len(g.out) > 0 {
			n := copy(p, g.out)
			g.out = g.out[n:]
			return n, nil
		}
		if g.readErr != nil {
			return 0, g.readErr
		}
		if g.mode == gatePass {
			return g.r.Read(p)
		}
		var chunk [gateReadChunkLen]byte
		n, err := g.r.Read(chunk[:])
		g.in = append(g.in, chunk[:n]...)
		g.scan()
		if err != nil {
			g.readErr = err
		}
	}
}

// failBefore answers a request with the error of a rule. The request does not
// reach the server. In a transaction, the server gets a statement that gives
// the transaction the state after the error. A failed COMMIT ends the
// transaction, as on the server.
func (g *faultGate) failBefore(p []byte, pen *pendingStatement, err error) (int, error) {
	if pen.op.Fault() == dokime.FaultConnLost {
		g.closeConn()
		return 0, err
	}
	// The fault of a rule happens only in the test process. The repair gives
	// the transaction on the server the state after a real error.
	sql := ""
	_ = pen.op.Repair(dokime.TxRepair{
		Abort:    func(stmt string) error { sql = stmt; return nil },
		Rollback: func() error { sql = rollbackSQL; return nil },
	})
	if sql == "" {
		g.answer(err, pen.status)
		return len(p), nil
	}
	g.mode, g.fault = gateReplace, err
	if sendErr := g.sendQuery(sql); sendErr != nil {
		return 0, sendErr
	}
	return len(p), nil
}

func (g *faultGate) sendQuery(sql string) error {
	buf, err := (&pgproto3.Query{String: sql}).Encode(nil)
	if err != nil {
		return err
	}
	_, err = g.w.Write(buf)
	return err
}

func (g *faultGate) closeConn() {
	if c, ok := g.w.(io.Closer); ok {
		_ = c.Close()
	}
}

// answer puts the error and the ReadyForQuery message into the bytes for pgx.
func (g *faultGate) answer(err error, status byte) {
	var encErr error
	if g.out, encErr = errorResponse(err).Encode(g.out); encErr != nil {
		g.readErr = encErr
		return
	}
	if g.out, encErr = (&pgproto3.ReadyForQuery{TxStatus: status}).Encode(g.out); encErr != nil {
		g.readErr = encErr
	}
}

// scan handles the complete messages of the server.
func (g *faultGate) scan() {
	for g.mode != gatePass && len(g.in) >= msgHeaderLen {
		size := 1 + int(binary.BigEndian.Uint32(g.in[1:]))
		if size > len(g.in) {
			return
		}
		msg := g.in[:size]
		switch msg[0] {
		case msgNotice, msgNotification, msgParameter:
			g.out = append(g.out, msg...)
		case msgReady:
			g.ready(msg)
		default:
			if g.mode == gateAfter {
				g.serverError = g.serverError || msg[0] == msgError
				g.held = append(g.held, msg...)
			}
		}
		g.in = g.in[size:]
	}
	if g.mode == gatePass {
		// The bytes after the response belong to the next response.
		g.out = append(g.out, g.in...)
		g.in = g.in[:0]
	}
}

// ready handles the end of the response of the server.
func (g *faultGate) ready(msg []byte) {
	status := msg[msgHeaderLen]
	if g.mode == gateAfter && !g.finishAfter(msg, status) {
		return
	}
	g.answer(g.fault, status)
	g.mode = gatePass
}

// finishAfter handles the end of a statement that ran in gateAfter mode. It
// returns true if the error of the rule is the answer.
func (g *faultGate) finishAfter(msg []byte, status byte) bool {
	if g.serverError {
		g.out = append(append(g.out, g.held...), msg...)
		g.mode = gatePass
		return false
	}
	g.fault = g.op.After()
	if g.op.Fault() == dokime.FaultConnLost {
		g.closeConn()
		g.readErr, g.mode = g.fault, gatePass
		return false
	}
	// The transaction must fail, as after a real error. The next response is
	// the response of this statement. After the effect, a COMMIT or a ROLLBACK
	// ended the transaction, so the rule needs no rollback.
	abort := ""
	_ = g.op.Repair(dokime.TxRepair{
		Abort: func(stmt string) error { abort = stmt; return nil },
	})
	if abort == "" || status != txStatusInTx {
		return true
	}
	g.mode = gateReplace
	if err := g.sendQuery(abort); err != nil {
		g.readErr, g.mode = err, gatePass
	}
	return false
}

// errorResponse returns the message of the server for err. A
// *[pgconn.PgError] keeps its fields. Another error gets the code XX000. The
// end of a context gets the code of a canceled statement.
func errorResponse(err error) *pgproto3.ErrorResponse {
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
		return &pgproto3.ErrorResponse{
			Severity:            pgErr.Severity,
			SeverityUnlocalized: pgErr.SeverityUnlocalized,
			Code:                pgErr.Code,
			Message:             pgErr.Message,
			Detail:              pgErr.Detail,
			Hint:                pgErr.Hint,
			SchemaName:          pgErr.SchemaName,
			TableName:           pgErr.TableName,
			ColumnName:          pgErr.ColumnName,
			DataTypeName:        pgErr.DataTypeName,
			ConstraintName:      pgErr.ConstraintName,
		}
	}
	code, msg := "XX000", err.Error()
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		code, msg = codeQueryCanceled, "canceling statement due to user request"
	}
	return &pgproto3.ErrorResponse{
		Severity:            severityError,
		SeverityUnlocalized: severityError,
		Code:                code,
		Message:             msg,
	}
}
