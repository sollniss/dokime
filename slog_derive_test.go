package dokime_test

import (
	"bytes"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
)

// TestNewSlogHandler_DerivedLoggersMatchDirectHandler checks the loggers from
// WithAttrs and WithGroup on the handler of dokime. They must write the same
// text as the same calls on a handler of slog. The trees of loggers come from a seeded
// generator. Each tree has branches with the same parent.
func TestNewSlogHandler_DerivedLoggersMatchDirectHandler(t *testing.T) {
	noTime := &slog.HandlerOptions{ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
		if len(groups) == 0 && a.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return a
	}}
	var got bytes.Buffer
	opt := dokime.WithSlogHandler(func(io.Writer) slog.Handler { return slog.NewTextHandler(&got, noTime) })
	ctx := t.Context()
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		gen := rand.New(rand.NewPCG(1, 2))
		for tree := range 200 {
			got.Reset()
			var want bytes.Buffer
			type pair struct{ dokime, direct *slog.Logger }
			loggers := []pair{{
				slog.New(dokime.NewSlogHandler(s, opt)),
				slog.New(slog.NewTextHandler(&want, noTime)),
			}}
			for step := range 30 {
				p := loggers[gen.IntN(len(loggers))]
				key := "k" + strconv.Itoa(step)
				switch gen.IntN(4) {
				case 0:
					loggers = append(loggers, pair{p.dokime.With(key, step), p.direct.With(key, step)})
				case 1:
					loggers = append(loggers, pair{p.dokime.WithGroup(key), p.direct.WithGroup(key)})
				default:
					p.dokime.InfoContext(ctx, "msg", "n", step)
					p.direct.InfoContext(ctx, "msg", "n", step)
				}
			}
			if got.String() != want.String() {
				t.Fatalf("tree %d:\n got:\n%s\nwant:\n%s", tree, got.String(), want.String())
			}
		}
	})
}

// prefixHandler exercises the right of WithAttrs to modify its argument.
type prefixHandler struct{ slog.Handler }

func (h prefixHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	for i := range attrs {
		attrs[i].Key = "test_" + attrs[i].Key
	}
	return h.Handler.WithAttrs(attrs)
}

func TestNewSlogHandler_EachHandlerOwnsItsAttrs(t *testing.T) {
	var out bytes.Buffer
	opt := dokime.WithSlogHandler(func(io.Writer) slog.Handler {
		return prefixHandler{slog.NewTextHandler(&out, nil)}
	})
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		logger := slog.New(dokime.NewSlogHandler(s, opt)).With("key", "value")
		for _, name := range []string{"first", "second"} {
			s.Run(name, func(_ *testing.T, child *httpenv.Session) {
				logger.InfoContext(child.Context(), "hello")
			})
		}
	})
	if strings.Count(out.String(), " test_key=value\n") != 2 {
		t.Errorf("the same attribute must reach both handlers:\n%s", out.String())
	}
}

// lockedBuffer is a destination of syncDestinations. The handlers of 1 test
// can write to it from more than 1 goroutine.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// syncDestinations gives each handler from the factory its own destination.
type syncDestinations struct {
	mu   sync.Mutex
	bufs []*lockedBuffer
}

func (d *syncDestinations) factory(w io.Writer) slog.Handler {
	if w == io.Discard {
		return slog.NewTextHandler(w, nil)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	b := &lockedBuffer{}
	d.bufs = append(d.bufs, b)
	return slog.NewTextHandler(b, nil)
}

// ownerOf returns the name of the sub-test that the records in text come
// from, or "". If the records come from 2 sub-tests, ownerOf fails the test.
func ownerOf(t *testing.T, text string, names []string) string {
	t.Helper()
	owner := ""
	for _, name := range names {
		if !strings.Contains(text, "name="+name) {
			continue
		}
		if owner != "" {
			t.Fatalf("1 destination has the records of %s and %s", owner, name)
		}
		owner = name
	}
	return owner
}

// TestNewSlogHandler_ParallelSubTestsShareDerivedLoggers sends the records of
// parallel sub-tests through a shared derived logger and through a new
// derived logger for each request. Each sub-test must get exactly 1
// destination, with only its own records.
func TestNewSlogHandler_ParallelSubTestsShareDerivedLoggers(t *testing.T) {
	dest := &syncDestinations{}
	env, err := httpenv.New(func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
		logger := slog.New(dokime.NewSlogHandler(s, dokime.WithSlogHandler(dest.factory)))
		shared := logger.With("svc", "x").WithGroup("g")
		mux := http.NewServeMux()
		mux.HandleFunc("GET /{name}/{i}", func(w http.ResponseWriter, r *http.Request) {
			name := r.PathValue("name")
			shared.InfoContext(r.Context(), "shared", "name", name)
			logger.With("req", r.PathValue("i")).InfoContext(r.Context(), "request", "name", name)
			w.WriteHeader(http.StatusOK)
		})
		return mux
	})
	if err != nil {
		t.Fatal(err)
	}
	const requests = 50
	names := []string{"a1", "b2", "c3", "d4", "e5", "f6", "g7", "h8"}
	t.Run("group", func(t *testing.T) {
		env.Run(t, func(s *httpenv.Session) {
			for _, name := range names {
				s.Run(name, func(t *testing.T, s *httpenv.Session) {
					t.Parallel()
					for i := range requests {
						s.App.GET("/" + name + "/" + strconv.Itoa(i)).Expect().Status(http.StatusOK)
					}
				})
			}
		})
	})

	if len(dest.bufs) != len(names) {
		t.Fatalf("got %d destinations, want 1 for each of the %d sub-tests", len(dest.bufs), len(names))
	}
	seen := map[string]bool{}
	for _, b := range dest.bufs {
		text := b.buf.String()
		owner := ownerOf(t, text, names)
		if owner == "" || seen[owner] {
			t.Fatalf("destination without an own sub-test (owner %q):\n%s", owner, text)
		}
		seen[owner] = true
		if n := strings.Count(text, "\n"); n != 2*requests {
			t.Errorf("%s: got %d records, want %d", owner, n, 2*requests)
		}
	}
}
