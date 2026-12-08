package pgxstore

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// appTracer calls the tracer of the application for each trace, so a tracer
// in the pool configuration of the application still sees each call.
type appTracer struct {
	// inner is the tracer of the application, or nil.
	inner pgx.QueryTracer
}

var (
	_ pgx.QueryTracer       = (*appTracer)(nil)
	_ pgx.BatchTracer       = (*appTracer)(nil)
	_ pgx.CopyFromTracer    = (*appTracer)(nil)
	_ pgx.PrepareTracer     = (*appTracer)(nil)
	_ pgx.ConnectTracer     = (*appTracer)(nil)
	_ pgxpool.AcquireTracer = (*appTracer)(nil)
	_ pgxpool.ReleaseTracer = (*appTracer)(nil)
)

func (tr *appTracer) TraceQueryStart(
	ctx context.Context,
	conn *pgx.Conn,
	data pgx.TraceQueryStartData,
) context.Context {
	if tr.inner != nil {
		ctx = tr.inner.TraceQueryStart(ctx, conn, data)
	}
	return ctx
}

func (tr *appTracer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if tr.inner != nil {
		tr.inner.TraceQueryEnd(ctx, conn, data)
	}
}

func (tr *appTracer) TraceBatchStart(
	ctx context.Context,
	conn *pgx.Conn,
	data pgx.TraceBatchStartData,
) context.Context {
	if t, ok := tr.inner.(pgx.BatchTracer); ok {
		ctx = t.TraceBatchStart(ctx, conn, data)
	}
	return ctx
}

func (tr *appTracer) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	if t, ok := tr.inner.(pgx.BatchTracer); ok {
		t.TraceBatchQuery(ctx, conn, data)
	}
}

func (tr *appTracer) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	if t, ok := tr.inner.(pgx.BatchTracer); ok {
		t.TraceBatchEnd(ctx, conn, data)
	}
}

func (tr *appTracer) TraceCopyFromStart(
	ctx context.Context, conn *pgx.Conn, data pgx.TraceCopyFromStartData,
) context.Context {
	if t, ok := tr.inner.(pgx.CopyFromTracer); ok {
		ctx = t.TraceCopyFromStart(ctx, conn, data)
	}
	return ctx
}

func (tr *appTracer) TraceCopyFromEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceCopyFromEndData) {
	if t, ok := tr.inner.(pgx.CopyFromTracer); ok {
		t.TraceCopyFromEnd(ctx, conn, data)
	}
}

func (tr *appTracer) TracePrepareStart(
	ctx context.Context, conn *pgx.Conn, data pgx.TracePrepareStartData,
) context.Context {
	if t, ok := tr.inner.(pgx.PrepareTracer); ok {
		ctx = t.TracePrepareStart(ctx, conn, data)
	}
	return ctx
}

func (tr *appTracer) TracePrepareEnd(ctx context.Context, conn *pgx.Conn, data pgx.TracePrepareEndData) {
	if t, ok := tr.inner.(pgx.PrepareTracer); ok {
		t.TracePrepareEnd(ctx, conn, data)
	}
}

func (tr *appTracer) TraceConnectStart(ctx context.Context, data pgx.TraceConnectStartData) context.Context {
	if t, ok := tr.inner.(pgx.ConnectTracer); ok {
		ctx = t.TraceConnectStart(ctx, data)
	}
	return ctx
}

func (tr *appTracer) TraceConnectEnd(ctx context.Context, data pgx.TraceConnectEndData) {
	if t, ok := tr.inner.(pgx.ConnectTracer); ok {
		t.TraceConnectEnd(ctx, data)
	}
}

func (tr *appTracer) TraceAcquireStart(
	ctx context.Context, pool *pgxpool.Pool, data pgxpool.TraceAcquireStartData,
) context.Context {
	if t, ok := tr.inner.(pgxpool.AcquireTracer); ok {
		ctx = t.TraceAcquireStart(ctx, pool, data)
	}
	return ctx
}

func (tr *appTracer) TraceAcquireEnd(ctx context.Context, pool *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	if t, ok := tr.inner.(pgxpool.AcquireTracer); ok {
		t.TraceAcquireEnd(ctx, pool, data)
	}
}

func (tr *appTracer) TraceRelease(pool *pgxpool.Pool, data pgxpool.TraceReleaseData) {
	if t, ok := tr.inner.(pgxpool.ReleaseTracer); ok {
		t.TraceRelease(pool, data)
	}
}
