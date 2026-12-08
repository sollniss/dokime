package dokime_test

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
)

// fakeConn is a handle of a protocol that is not HTTP. So these tests test the
// generic registry, not the HTTP adapter that uses the registry.
type fakeConn struct {
	name string
	rec  *dokime.Recorder
}

// fakeCall is the payload of a call of the fake protocol.
type fakeCall struct {
	Subject string
	Body    string
}

func (c *fakeCall) DescribeCall() string { return "publish " + c.Subject }

func (c *fakeConn) Publish(subject, body string) {
	c.rec.Record(dokime.Call{
		Op:       "pub",
		Route:    subject,
		Exchange: &fakeCall{Subject: subject, Body: body},
	})
}

// subjectMatcher matches the routes of messages. A pattern that ends with ".>"
// matches all routes with that prefix. The HTTP parser cannot read such a
// pattern.
func subjectMatcher(pattern string) (dokime.CallMatcher, error) {
	if pattern == "" {
		return nil, errors.New("fake: empty subject pattern")
	}
	if tail, ok := strings.CutSuffix(pattern, ".>"); ok {
		return dokime.MatcherFunc(pattern, func(c *dokime.Call) bool {
			return strings.HasPrefix(c.Route, tail+".")
		}), nil
	}
	return dokime.MatcherFunc(pattern, func(c *dokime.Call) bool {
		return c.Route == pattern
	}), nil
}

// withFakeUpstream registers an upstream of the fake protocol, as an adapter
// in a different module does.
func withFakeUpstream(name string, opened *atomic.Int32) dokime.EnvironmentOption {
	return dokime.WithUpstream(name,
		func(_ *testing.T, c *dokime.UpstreamContext) (*fakeConn, error) {
			opened.Add(1)
			return &fakeConn{name: c.Name(), rec: c.Recorder()}, nil
		},
		dokime.WithMatcher(subjectMatcher),
	)
}

func fakeEnv(t *testing.T, opts ...dokime.EnvironmentOption) *httpenv.Environment {
	t.Helper()
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
		opts...,
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestUpstream_RecordsCallsOfAnotherProtocol(t *testing.T) {
	var opened atomic.Int32
	env := fakeEnv(t, withFakeUpstream("orders", &opened))

	env.Run(t, func(s *httpenv.Session) {
		conn := s.Upstream[*fakeConn]("orders").Ref
		conn.Publish("orders.created", `{"id":1}`)
		conn.Publish("orders.shipped", `{"id":1}`)

		up := s.Upstream[*fakeConn]("orders")
		up.Calls("orders.created").Count(1)
		up.Calls("orders.>").Count(2)
		up.Calls("orders.cancelled").None()

		got := dokime.MustExchangeOf[*fakeCall](up.Calls("orders.created").Last())
		if got.Body != `{"id":1}` {
			t.Errorf("payload body: got %q", got.Body)
		}
	})
}

func TestUpstream_SeparatesUpstreamsOfOneHandleType(t *testing.T) {
	// Such fakes are the reason that dokime finds an upstream by its name,
	// not by its type.
	var a, b atomic.Int32
	env := fakeEnv(t, withFakeUpstream("orders", &a), withFakeUpstream("billing", &b))

	env.Run(t, func(s *httpenv.Session) {
		s.Upstream[*fakeConn]("orders").Ref.Publish("orders.created", "x")
		s.Upstream[*fakeConn]("billing").Ref.Publish("billing.charged", "y")

		// Each upstream sees only its own calls.
		s.Upstream[*fakeConn]("orders").Calls("orders.created").Count(1)
		s.Upstream[*fakeConn]("orders").Calls("billing.charged").None()
		s.Upstream[*fakeConn]("billing").Calls("billing.charged").Count(1)
	})
}

func TestUpstream_OpensLazilyAndOnce(t *testing.T) {
	t.Run("sequential", func(t *testing.T) {
		var opened atomic.Int32
		env := fakeEnv(t, withFakeUpstream("orders", &opened))

		env.Run(t, func(s *httpenv.Session) {
			if got := opened.Load(); got != 0 {
				t.Fatalf("upstream opened before first lookup: %d", got)
			}
			first := s.Upstream[*fakeConn]("orders").Ref
			second := s.Upstream[*fakeConn]("orders").Ref
			if got := opened.Load(); got != 1 {
				t.Errorf("expected exactly one open, got %d", got)
			}
			if first != second {
				t.Error("expected the same handle on repeat lookup")
			}
		})
	})
	t.Run("concurrent", func(t *testing.T) {
		// More than 1 goroutine gets the upstream for the first time at the
		// same time. With the -race flag, this case also tests the shared
		// recorder.
		var opened atomic.Int32
		env := fakeEnv(t, withFakeUpstream("orders", &opened))

		env.Run(t, func(s *httpenv.Session) {
			const n = 8
			s.Concurrent(n, func(_ dokime.TestingT, s *httpenv.Session, i int) bool {
				s.Upstream[*fakeConn]("orders").Ref.Publish("orders.created", strconv.Itoa(i))
				return true
			})
			if got := opened.Load(); got != 1 {
				t.Errorf("expected exactly one open under concurrency, got %d", got)
			}
			s.Upstream[*fakeConn]("orders").Calls("orders.created").Count(n)
		})
	})
}

func TestUpstream_OpenMayLookUpAnotherUpstream(t *testing.T) {
	var billingOpened atomic.Int32
	env := fakeEnv(t,
		withFakeUpstream("billing", &billingOpened),
		// This adapter needs a different upstream while it opens.
		dokime.WithUpstream("orders",
			func(_ *testing.T, c *dokime.UpstreamContext) (*fakeConn, error) {
				billing := dokime.CoreOf(c.Session()).Upstream[*fakeConn]("billing").Ref
				return &fakeConn{name: c.Name() + "->" + billing.name, rec: c.Recorder()}, nil
			},
			dokime.WithMatcher(subjectMatcher),
		),
	)

	env.Run(t, func(s *httpenv.Session) {
		opened := make(chan *fakeConn, 1)
		go func() { opened <- s.Upstream[*fakeConn]("orders").Ref }()

		select {
		case conn := <-opened:
			if conn.name != "orders->billing" {
				t.Fatalf("sibling lookup during open failed: %q", conn.name)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("opening an upstream that looks up a sibling deadlocked")
		}
		if got := billingOpened.Load(); got != 1 {
			t.Fatalf("expected the sibling to open once, got %d", got)
		}
	})
}

func TestUpstream_LookupPanics(t *testing.T) {
	for _, tc := range []struct {
		name   string
		lookup func(s *httpenv.Session)
		want   []string
	}{
		{
			name:   "wrong handle type",
			lookup: func(s *httpenv.Session) { _ = s.Upstream[*http.Client]("orders") },
			want:   []string{"handle type mismatch"},
		},
		{
			name:   "unknown name",
			lookup: func(s *httpenv.Session) { _ = s.Upstream[*fakeConn]("nope") },
			want:   []string{"nope", "registered:", "orders"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var opened atomic.Int32
			fakeEnv(t, withFakeUpstream("orders", &opened)).Run(t, func(s *httpenv.Session) {
				defer func() {
					msg := fmt.Sprint(recover())
					for _, want := range tc.want {
						if !strings.Contains(msg, want) {
							t.Errorf("panic %q is missing %q", msg, want)
						}
					}
				}()
				tc.lookup(s)
			})
		})
	}
}

func TestWithUpstream_RejectsInvalidRegistration(t *testing.T) {
	var opened atomic.Int32
	for _, tc := range []struct {
		name string
		opts []dokime.EnvironmentOption
		want string
	}{
		{"empty name", []dokime.EnvironmentOption{withFakeUpstream("", &opened)}, "name must not be empty"},
		{"nil open", []dokime.EnvironmentOption{dokime.WithUpstream[*fakeConn]("orders", nil)}, "open must not be nil"},
		{"name of another protocol", []dokime.EnvironmentOption{
			httpenv.WithUpstream("payments", http.NewServeMux()),
			withFakeUpstream("payments", &opened),
		}, "payments"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := httpenv.New(
				func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
				tc.opts...,
			)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want an error with %q", err, tc.want)
			}
		})
	}
}

func TestUpstream_OpensOncePerTopLevelTest(t *testing.T) {
	var opened atomic.Int32
	env := fakeEnv(t, withFakeUpstream("orders", &opened))
	for _, name := range []string{"first", "second"} {
		t.Run(name, func(t *testing.T) {
			env.Run(t, func(s *httpenv.Session) {
				_ = s.Upstream[*fakeConn]("orders")
				// A sub-test uses the upstream of its top-level test.
				s.Run("child", func(_ *testing.T, s *httpenv.Session) {
					_ = s.Upstream[*fakeConn]("orders")
				})
			})
		})
	}
	if got := opened.Load(); got != 2 {
		t.Errorf("opened %d times, want once for each of the 2 top-level tests", got)
	}
}

func TestUpstream_RecorderKeepsOrderAcrossProtocols(t *testing.T) {
	// All protocols share 1 recorder, so the calls of the session are in the
	// order of the calls.
	var opened atomic.Int32
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := charge(r.Context(), httpenv.EgressClientFor(s)); err != nil {
					http.Error(w, err.Error(), http.StatusBadGateway)
				}
			})
		},
		httpenv.WithUpstream("pay.example", http.NotFoundHandler(), dokime.WithName("payments")),
		withFakeUpstream("orders", &opened),
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		s.Upstream[*fakeConn]("orders").Ref.Publish("orders.created", "before")
		s.App.POST("/charge").Expect().Status(http.StatusOK)
		s.Upstream[*fakeConn]("orders").Ref.Publish("orders.shipped", "after")

		var got []string
		for _, c := range dokime.CoreOf(s).CallsMatching("all", everyCall{}).All() {
			got = append(got, c.Upstream+" "+c.Route)
		}
		want := []string{"orders orders.created", "payments /v1/charges", "orders orders.shipped"}
		if !slices.Equal(got, want) {
			t.Errorf("calls = %q, want %q", got, want)
		}

		// The call set of 1 upstream holds only the calls of that upstream.
		s.Upstream[*fakeConn]("orders").CallsMatching(everyCall{}).Count(2)
	})
}

type everyCall struct{}

func (everyCall) MatchCall(*dokime.Call) bool { return true }
func (everyCall) String() string              { return "*" }

func TestUpstream_SubTestSeesOnlyOwnCalls(t *testing.T) {
	var opened atomic.Int32
	env := fakeEnv(t, withFakeUpstream("orders", &opened))

	env.Run(t, func(s *httpenv.Session) {
		s.Upstream[*fakeConn]("orders").Ref.Publish("orders.created", "parent")
		s.Upstream[*fakeConn]("orders").Calls("orders.created").Count(1)

		s.Run("child sees only its own", func(_ *testing.T, s *httpenv.Session) {
			s.Upstream[*fakeConn]("orders").Calls("orders.created").None()
			s.Upstream[*fakeConn]("orders").Ref.Publish("orders.created", "child")
			s.Upstream[*fakeConn]("orders").Calls("orders.created").Count(1)
		})

		s.Run("sibling is unaffected", func(_ *testing.T, s *httpenv.Session) {
			s.Upstream[*fakeConn]("orders").Calls("orders.created").None()
		})

		s.Upstream[*fakeConn]("orders").Calls("orders.created").Count(2)
	})
}

func TestUpstream_OpenErrorFailsTest(t *testing.T) {
	env := fakeEnv(t, dokime.WithUpstream("broken",
		func(*testing.T, *dokime.UpstreamContext) (*fakeConn, error) {
			return nil, errors.New("boom")
		},
	))

	failed := dokimetest.Failed(func(t *testing.T) {
		env.Run(t, func(s *httpenv.Session) {
			_ = s.Upstream[*fakeConn]("broken")
		})
	})
	if !failed {
		t.Error("an opener error must fail the test")
	}
}

func TestUpstream_PanicInOpenDoesNotBlockNextCall(t *testing.T) {
	// The open function panics on the first call. The next call must not wait
	// for the first call forever.
	var opens atomic.Int32
	env := fakeEnv(t, dokime.WithUpstream("flaky",
		func(*testing.T, *dokime.UpstreamContext) (*fakeConn, error) {
			if opens.Add(1) == 1 {
				panic("boom")
			}
			return &fakeConn{name: "flaky"}, nil
		},
	))

	env.Run(t, func(s *httpenv.Session) {
		func() {
			defer func() {
				if r := recover(); r != "boom" {
					t.Errorf("the panic of the open function: got %v, want boom", r)
				}
			}()
			_ = s.Upstream[*fakeConn]("flaky")
		}()
		done := make(chan string, 1)
		go func() { done <- s.Upstream[*fakeConn]("flaky").Ref.name }()
		select {
		case name := <-done:
			if name != "flaky" {
				t.Errorf("handle name = %q, want flaky", name)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the call after the panic waits for the first call")
		}
	})
}

func TestUpstream_AliasSeesCallsOfUpstream(t *testing.T) {
	// The recorder writes the calls under the registered name, so the handle
	// must use that name for its scope.
	env := fakeEnv(t, dokime.WithUpstream("orders",
		func(_ *testing.T, c *dokime.UpstreamContext) (*fakeConn, error) {
			return &fakeConn{name: c.Name(), rec: c.Recorder()}, nil
		},
		dokime.WithMatcher(subjectMatcher),
		dokime.WithAliases("o"),
	))

	env.Run(t, func(s *httpenv.Session) {
		s.Upstream[*fakeConn]("o").Ref.Publish("orders.created", "x")

		byAlias := s.Upstream[*fakeConn]("o")
		if got := byAlias.Name(); got != "orders" {
			t.Errorf("Name() through alias = %q, want %q", got, "orders")
		}
		byAlias.Calls("orders.created").Count(1)
		s.Upstream[*fakeConn]("orders").Calls("orders.created").Count(1)
	})
}

func TestRecorder_ErrorfFailsRunningSubTest(t *testing.T) {
	var opened atomic.Int32
	var childFailed, siblingFailed bool
	failed := dokimetest.Failed(func(t *testing.T) {
		env := fakeEnv(t, withFakeUpstream("orders", &opened))
		env.Run(t, func(s *httpenv.Session) {
			conn := s.Upstream[*fakeConn]("orders").Ref
			s.Run("child", func(t *testing.T, _ *httpenv.Session) {
				conn.rec.Errorf("adapter failure")
				childFailed = t.Failed()
			})
			s.Run("sibling", func(t *testing.T, _ *httpenv.Session) {
				siblingFailed = t.Failed()
			})
		})
	})
	if !failed {
		t.Error("Recorder.Errorf must fail the test")
	}
	if !childFailed {
		t.Error("Recorder.Errorf must fail the sub-test that runs now")
	}
	if siblingFailed {
		t.Error("Recorder.Errorf must not fail a later sibling sub-test")
	}
}
