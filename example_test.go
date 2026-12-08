// Package dokime_test holds the example regions that godocsync copies into the
// Example blocks of godoc comments. The markers "#example Name" and
// "#endexample" start and end each region. To copy your changes into the godoc
// comments, run godocsync -fix. The examples of package httpenv are in
// httpenv/example_test.go.
package dokime_test

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/internal/docs/authx"
	"github.com/sollniss/dokime/internal/docs/jsonq"
)

// HTTP apps (http_app.go).

type MyReq struct {
	httpenv.RequestBase[*MyReq, *MyResp]
	// AuthExt adds builder methods,
	// for example WithBearer.
	authx.AuthExt[*MyReq]
}

type MyResp struct {
	httpenv.ResponseBase[*MyResp]
	// JSONExt adds response assertions,
	// for example JSON.
	jsonq.JSONExt[*MyResp]
}

type myOpt struct {
	httpenv.BaseSendOption

	value string
}

func MyOption(v string) httpenv.SendOption {
	return myOpt{value: v}
}

// timingOpt is the type of the SendSteps example. Every send shares the
// registered timingOpt value. The state of 1 send is in the closure of its
// OnComplete step.
var _ httpenv.SendInterceptor = (*timingOpt)(nil)

type timingOpt struct {
	httpenv.BaseSendOption

	mu        sync.Mutex
	durations []time.Duration
}

func (o *timingOpt) InterceptSend(
	_ *testing.T, _ *httpenv.SendContext,
) httpenv.SendSteps {
	start := time.Now()
	return httpenv.SendSteps{
		OnComplete: func(*testing.T, *httpenv.Response) {
			o.mu.Lock()
			o.durations = append(o.durations, time.Since(start))
			o.mu.Unlock()
		},
	}
}

// Request mixins and response mixins (mixin.go).

type AuthExt[Self httpenv.RequestMixin] struct {
	*httpenv.RequestMixinBase[Self]
}

func (e *AuthExt[Self]) WithBearer(tok string) Self {
	e.Request = e.Request.
		Header("Authorization", "Bearer "+tok)
	return e.Owner
}

// Fixtures (fixture.go).

// Category is the entity of the FixtureTree example.
type Category struct {
	ID       int
	ParentID int
}

func _() {
	s := &httpenv.Session{}
	var root Category

	/* #example Core.FixtureTree */
	all := s.FixtureTree(root, 2, 2)
	// all holds 6 entities in this order:
	//
	//	root
	//	├── all[0]
	//	│   ├── all[1]
	//	│   └── all[2]
	//	└── all[3]
	//	    ├── all[4]
	//	    └── all[5]
	/* #endexample */
	_ = all
}

// The key of a session value (key.go).

// Account is the entity of the NewKey example.
type Account struct{ ID string }

func _(s *httpenv.Session) {
	/* #example NewKey 1 */
	var account = dokime.NewKey[Account](nil)
	/* #endexample */

	/* #example NewKey 2 */
	account.Set(s, s.Fixture[Account]())
	/* #endexample */

	/* #example NewKey 3 */
	id := account.Get(s).ID
	s.App.GET("/accounts/" + id).Expect()
	/* #endexample */
}

// Interceptors (http_app.go).

var _ httpenv.SendInterceptor = logOpt{}

// quietOpt is a flag option with no behavior of its own.
type quietOpt struct{ httpenv.BaseSendOption }

func Quiet() httpenv.SendOption { return quietOpt{} }

// logOpt writes each request and its response to the test log.
type logOpt struct{ httpenv.BaseSendOption }

func (logOpt) InterceptSend(
	t *testing.T,
	c *httpenv.SendContext,
) httpenv.SendSteps {
	if slices.Contains(c.Options(), Quiet()) {
		// Another option of the same send
		// disables the log.
		return httpenv.SendSteps{}
	}
	httpReq := c.HTTPRequest()
	t.Logf("-> %s %s %s",
		httpReq.Method,
		httpReq.URL,
		c.Request().BodyBytes(),
	)
	return httpenv.SendSteps{
		OnComplete: func(t *testing.T, resp *httpenv.Response) {
			t.Logf("<- %s %s: %d %s",
				httpReq.Method,
				httpReq.URL,
				resp.Raw.StatusCode,
				resp.Body,
			)
		},
	}
}

// Values that a response keeps (http_response.go).

// Document and decode replace the types of an extension.
type Document struct{}

func decode([]byte) (*Document, error) { return &Document{}, nil }

type docKey struct{}

func doc(r *httpenv.Response) (*Document, error) {
	build := func() (*Document, error) {
		return decode(r.Body)
	}
	return r.Cached(docKey{}, build)
}

var _ = doc

// The repair of a transaction after a fault (store_tap.go).

func _(ctx context.Context, tx *sql.Tx, op *dokime.StatementOp) error {
	/* #example TxRepair */
	if ruleErr := op.Before(); ruleErr != nil {
		_ = op.Repair(dokime.TxRepair{
			Abort: func(stmt string) error {
				// stmt fails on purpose.
				_, err := tx.ExecContext(ctx, stmt)
				if errors.Is(err, sql.ErrConnDone) {
					return err
				}
				return nil
			},
			Rollback: func() error {
				return tx.Rollback()
			},
		})
		op.End(dokime.StatementEnd{Err: ruleErr})
		return ruleErr
	}
	/* #endexample */
	return nil
}
