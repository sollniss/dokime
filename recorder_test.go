package dokime_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
)

// ctxBus is the handle of a fake upstream of another protocol. Its calls go
// to the recorder with and without a context.
type ctxBus struct {
	rec *dokime.Recorder
}

func (b *ctxBus) publish(ctx context.Context, subject string) {
	b.rec.RecordContext(ctx, dokime.Call{Op: "pub", Route: subject})
}

func (b *ctxBus) publishDetached(subject string) {
	b.rec.Record(dokime.Call{Op: "pub", Route: subject})
}

func TestRecorder_RecordContextTiesCallToInvocation(t *testing.T) {
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
		dokime.WithUpstream("bus", func(_ *testing.T, c *dokime.UpstreamContext) (*ctxBus, error) {
			return &ctxBus{rec: c.Recorder()}, nil
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *httpenv.Session) {
		bus := s.Upstream[*ctxBus]("bus").Ref
		inv := s.Invoke("job", func(ctx context.Context) error {
			bus.publish(ctx, "orders.accepted")
			bus.publishDetached("orders.accepted")
			return nil
		}).OK()

		all := dokime.MatcherFunc("pub", func(c *dokime.Call) bool { return c.Op == "pub" })
		// Only the call with the context of the invocation belongs to it.
		inv.CallsMatching(all).Count(1)
		s.Upstream[*ctxBus]("bus").CallsMatching(all).Count(2)
	})
}
