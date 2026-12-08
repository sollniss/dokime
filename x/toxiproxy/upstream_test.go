package toxiproxy_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/x/toxiproxy"
)

func TestWithUpstream_ForwardsToAddress(t *testing.T) {
	t.Parallel()
	upstream := httpUpstream(t)
	env := proxyEnvironment(t, toxiproxy.WithUpstream("dependency", upstream))
	env.Run(t, func(s *httpenv.Session) {
		p := toxiproxy.ControlFor(s, "dependency")
		if p.Upstream() != upstream || toxiproxy.AddrFor(s, "dependency") != p.Addr() {
			t.Fatal("registry lookup changed dependency or proxy address")
		}
		assertHTTPForwarding(t, p)
	})
}

func TestWithUpstreamFunc_OpensLazilyForRoot(t *testing.T) {
	var opened atomic.Int32
	var cleaned atomic.Bool
	var p *toxiproxy.Control
	env := proxyEnvironment(
		t,
		toxiproxy.WithUpstreamFunc("dependency", func(t *testing.T, uc *dokime.UpstreamContext) (string, error) {
			opened.Add(1)
			if uc.Name() != "dependency" {
				t.Errorf("factory name = %q", uc.Name())
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				io.WriteString(w, "upstream response")
			}))
			uc.Cleanup(func() {
				server.Close()
				cleaned.Store(true)
			})
			// The proxy closes before the upstream closes.
			uc.Cleanup(func() { assertNotListening(t, p.ListenAddr()) })
			return server.Listener.Addr().String(), nil
		}),
	)
	t.Run("root", func(t *testing.T) {
		env.Run(t, func(root *httpenv.Session) {
			if opened.Load() != 0 {
				t.Fatal("factory opened eagerly")
			}
			var childFault *toxiproxy.FaultControl
			root.Run("first lookup in child", func(t *testing.T, child *httpenv.Session) {
				p = toxiproxy.ControlFor(child, "dependency")
				childFault = addFault(t, p, toxiproxy.Latency(0, 0))
				assertHTTPForwarding(t, p)
			})
			if cleaned.Load() {
				t.Fatal("child cleanup closed the root's dependency")
			}
			if got := summary(p.History()); len(got) != 2 || got[1] != "remove "+childFault.Name() {
				t.Fatalf("first lookup did not bind fault cleanup to child: %v", got)
			}
			parent := toxiproxy.ControlFor(root, "dependency")
			if parent == p || parent.Name() != p.Name() ||
				toxiproxy.AddrFor(root, "dependency") != p.Addr() {
				t.Fatal("lookups must return test-bound handles over the root's proxy")
			}
			assertHTTPForwarding(t, parent)
			root.Run("sibling", func(t *testing.T, sibling *httpenv.Session) {
				assertHTTPForwarding(t, toxiproxy.ControlFor(sibling, "dependency"))
			})
		})
	})
	if opened.Load() != 1 || !cleaned.Load() {
		t.Fatalf("factory lifecycle: opens=%d, dependency cleaned=%v", opened.Load(), cleaned.Load())
	}
	assertNotListening(t, p.Addr())
}

func TestWithUpstreamFunc_OpensOncePerRoot(t *testing.T) {
	const roots = 8
	var opened atomic.Int32
	var names sync.Map
	upstream := httpUpstream(t)
	env := proxyEnvironment(
		t,
		toxiproxy.WithUpstreamFunc("dependency", func(*testing.T, *dokime.UpstreamContext) (string, error) {
			opened.Add(1)
			return upstream, nil
		}),
	)
	t.Run("roots", func(t *testing.T) {
		for index := range roots {
			t.Run(strconv.Itoa(index), func(t *testing.T) {
				t.Parallel()
				env.Run(t, func(s *httpenv.Session) {
					assertIndependentProxyRoot(t, s, &names)
				})
			})
		}
	})
	if opened.Load() != roots {
		t.Fatalf("factory opens = %d, want %d", opened.Load(), roots)
	}
}

func TestWithUpstream_RejectsInvalidRegistration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		opts []dokime.EnvironmentOption
		want string
	}{
		{name: "bad target", opts: []dokime.EnvironmentOption{toxiproxy.WithUpstream("dependency", "localhost:http")}, want: "upstream"},
		{name: "empty name", opts: []dokime.EnvironmentOption{toxiproxy.WithUpstream("", "127.0.0.1:1")}, want: "name must not be empty"},
		{name: "nil factory", opts: []dokime.EnvironmentOption{toxiproxy.WithUpstreamFunc("dependency", nil)}, want: "factory must not be nil"},
		{name: "nil option", opts: []dokime.EnvironmentOption{toxiproxy.WithUpstream("dependency", "127.0.0.1:1", nil)}, want: "nil option"},
		{name: "bad option", opts: []dokime.EnvironmentOption{
			toxiproxy.WithUpstreamFunc("dependency", func(*testing.T, *dokime.UpstreamContext) (string, error) {
				return "127.0.0.1:1", nil
			}, toxiproxy.WithAddress(nil)),
		}, want: "resolver must not be nil"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env, err := httpenv.New(func(*testing.T, *dokime.FactoryContext) http.Handler {
				return http.NotFoundHandler()
			}, tc.opts...)
			if env != nil || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("registration = %v, %v; want %q", env, err, tc.want)
			}
		})
	}
}

func TestWithUpstreamFunc_FailureRunsUpstreamCleanup(t *testing.T) {
	for _, mode := range []string{"factory error", "invalid target"} {
		t.Run(mode, func(t *testing.T) {
			var opened, cleaned, returned bool
			env := proxyEnvironment(
				t,
				toxiproxy.WithUpstreamFunc(
					"dependency",
					func(_ *testing.T, uc *dokime.UpstreamContext) (string, error) {
						opened = true
						uc.Cleanup(func() { cleaned = true })
						if mode == "factory error" {
							return "", errors.New("dependency startup failed")
						}
						return "localhost:http", nil
					},
				),
			)
			if !dokimetest.Failed(func(t *testing.T) {
				env.Run(t, func(s *httpenv.Session) {
					_ = toxiproxy.ControlFor(s, "dependency")
					returned = true
				})
			}) {
				t.Fatal("expected lookup failure")
			}
			if !opened || !cleaned || returned {
				t.Fatalf("failed factory lifecycle: opened=%v, cleaned=%v, returned=%v", opened, cleaned, returned)
			}
		})
	}
}

func TestWithUpstream_RejectsBubble(t *testing.T) {
	for _, mode := range []string{"fixed", "factory"} {
		t.Run(mode, func(t *testing.T) {
			var targetCalled, resolverCalled, reached, returned bool
			mapping := toxiproxy.WithAddress(func(listen string) string {
				resolverCalled = true
				return listen
			})
			option := toxiproxy.WithUpstream("dependency", "127.0.0.1:1", mapping)
			if mode == "factory" {
				option = toxiproxy.WithUpstreamFunc(
					"dependency",
					func(*testing.T, *dokime.UpstreamContext) (string, error) {
						targetCalled = true
						return "127.0.0.1:1", nil
					},
					mapping,
				)
			}
			env := proxyEnvironment(t, option)
			if !dokimetest.Failed(func(t *testing.T) {
				env.RunInBubble(t, func(s *httpenv.Session) {
					reached = true
					_ = toxiproxy.AddrFor(s, "dependency")
					returned = true
				})
			}) {
				t.Fatal("expected real TCP adapter to reject RunInBubble")
			}
			if !reached || returned || targetCalled || resolverCalled {
				t.Fatalf(
					"bubble guard: reached=%v, returned=%v, target=%v, resolver=%v",
					reached,
					returned,
					targetCalled,
					resolverCalled,
				)
			}
		})
	}
}

func assertIndependentProxyRoot(t *testing.T, s *httpenv.Session, names *sync.Map) {
	t.Helper()
	p := toxiproxy.ControlFor(s, "dependency")
	if _, loaded := names.LoadOrStore(p.Name(), true); loaded {
		t.Fatal("independent roots reused a proxy")
	}
	if len(p.History()) != 0 {
		t.Fatalf("root inherited another root's faults: %v", p.History())
	}
	outage := down(t, p)
	assertNotListening(t, p.Addr())
	if err := outage.Restore(); err != nil {
		t.Fatal(err)
	}
	assertHTTPForwarding(t, p)
	if len(p.History()) != 2 {
		t.Fatalf("independent root history contaminated: %v", p.History())
	}
}

func proxyEnvironment(t *testing.T, opts ...dokime.EnvironmentOption) *httpenv.Environment {
	t.Helper()
	env, err := httpenv.New(func(*testing.T, *dokime.FactoryContext) http.Handler {
		return http.NotFoundHandler()
	}, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return env
}
