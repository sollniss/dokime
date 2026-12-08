package httpenv_test

import (
	"crypto/rand"
	"crypto/x509"
	"encoding/hex"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
)

// protoHandler answers with the protocol, the TLS state, and the session that
// the handler sees.
func protoHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := ""
		if s, ok := dokime.SessionFromContext(r.Context()); ok {
			id = dokime.CoreOf(s).ID()
		}
		tlsState := "plain"
		if r.TLS != nil {
			tlsState = "tls"
		}
		_, _ = io.WriteString(w, r.Proto+" "+tlsState+" "+id)
	})
}

// runFunc is [httpenv.Environment.Run] or [httpenv.Environment.RunInBubble].
type runFunc = func(t *testing.T, fn func(s *httpenv.Session))

// forEachMode creates 1 environment for each network of the app: the loopback
// network, the in-process network, and a bubble. It calls fn in a sub-test
// with the run function of that network.
func forEachMode(
	t *testing.T,
	handler http.Handler,
	opts []dokime.EnvironmentOption,
	fn func(t *testing.T, run runFunc),
) {
	t.Helper()
	modes := []struct {
		name   string
		opts   []dokime.EnvironmentOption
		bubble bool
	}{
		{name: "loopback"},
		{name: "in-process", opts: []dokime.EnvironmentOption{httpenv.WithInProcessTransport()}},
		{name: "bubble", bubble: true},
	}
	for _, m := range modes {
		t.Run(m.name, func(t *testing.T) {
			env, err := httpenv.New(
				func(*testing.T, *dokime.FactoryContext) http.Handler { return handler },
				append(slices.Clone(opts), m.opts...)...,
			)
			if err != nil {
				t.Fatal(err)
			}
			run := env.Run
			if m.bubble {
				run = env.RunInBubble
			}
			fn(t, run)
		})
	}
}

// runModes runs fn on each network of the app.
func runModes(
	t *testing.T,
	handler http.Handler,
	opts []dokime.EnvironmentOption,
	fn func(t *testing.T, s *httpenv.Session),
) {
	t.Helper()
	forEachMode(t, handler, opts, func(t *testing.T, run runFunc) {
		run(t, func(s *httpenv.Session) { fn(t, s) })
	})
}

func TestWithTLS_ServesTLSAndHTTP2(t *testing.T) {
	runModes(t, protoHandler(), []dokime.EnvironmentOption{httpenv.WithTLS()}, func(t *testing.T, s *httpenv.Session) {
		if !strings.HasPrefix(s.App.BaseURL(), "https://") {
			t.Errorf("BaseURL = %s, want https", s.App.BaseURL())
		}
		if got, want := s.App.GET("/").Expect().String(), "HTTP/2.0 tls "+s.ID(); got != want {
			t.Errorf("handler sees %q, want %q", got, want)
		}
		// The client of the app trusts the certificate of the server.
		resp, err := s.App.Client().Get(s.App.BaseURL() + "/")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.TLS == nil || resp.ProtoMajor != 2 {
			t.Fatalf("Client: TLS %v, protocol %s", resp.TLS != nil, resp.Proto)
		}
		if key := resp.TLS.PeerCertificates[0].PublicKeyAlgorithm; key != x509.ECDSA {
			t.Errorf("certificate key %v, want ECDSA", key)
		}
	})
}

func TestWithTLS_Protocol(t *testing.T) {
	for _, tc := range []struct {
		name    string
		opts    []dokime.EnvironmentOption
		upgrade bool
		want    string
	}{
		{name: "default is plain HTTP", want: "HTTP/1.1 plain "},
		{
			name:    "WebSocket upgrade uses HTTP1",
			opts:    []dokime.EnvironmentOption{httpenv.WithTLS()},
			upgrade: true,
			want:    "HTTP/1.1 tls ",
		},
		{
			// The connection gives the session, because the request has no
			// header.
			name: "without session header uses HTTP1",
			opts: []dokime.EnvironmentOption{httpenv.WithTLS(), httpenv.WithoutSessionHeader()},
			want: "HTTP/1.1 tls ",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runModes(t, protoHandler(), tc.opts, func(t *testing.T, s *httpenv.Session) {
				req := s.App.GET("/")
				if tc.upgrade {
					req = req.Header("Connection", "Upgrade").Header("Upgrade", "websocket")
				}
				if got, want := req.Expect().String(), tc.want+s.ID(); got != want {
					t.Errorf("handler sees %q, want %q", got, want)
				}
			})
		})
	}
}

func TestWithDeterministicCrypto_TLSHandshakesRepeat(t *testing.T) {
	for _, tc := range []struct {
		name string
		app  func(_ *testing.T, s *dokime.FactoryContext) http.Handler
		opts []dokime.EnvironmentOption
	}{
		{
			name: "app TLS",
			app: func(*testing.T, *dokime.FactoryContext) http.Handler {
				return http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
			},
			opts: []dokime.EnvironmentOption{httpenv.WithTLS()},
		},
		{
			name: "upstream TLS",
			app: func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
				return tlsApp(httpenv.EgressClientFor(s), "https://api.example/x", &tlsSeen{})
			},
			opts: []dokime.EnvironmentOption{httpenv.WithUpstream("api.example", tlsUpstream(&tlsSeen{}))},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// dokimetest runs each test with the same name, so both runs get
			// the same seed.
			run := func() []string {
				var values []string
				env, err := httpenv.New(func(t *testing.T, s *dokime.FactoryContext) http.Handler {
					app := tc.app(t, s)
					return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						app.ServeHTTP(w, r)
						b := make([]byte, 8)
						_, _ = rand.Read(b)
						values = append(values, hex.EncodeToString(b))
					})
				}, append(slices.Clone(tc.opts), dokime.WithDeterministicCrypto())...)
				if err != nil {
					t.Fatal(err)
				}
				if dokimetest.Failed(func(t *testing.T) {
					env.Run(t, func(s *httpenv.Session) {
						for range 5 {
							s.App.GET("/").Expect().Status(http.StatusOK)
						}
					})
				}) {
					t.Fatal("the inner test failed")
				}
				return values
			}
			first, second := run(), run()
			if len(first) != 5 || !slices.Equal(first, second) {
				t.Errorf(
					"crypto/rand values differ between runs:\n%s\n%s",
					strings.Join(first, ","),
					strings.Join(second, ","),
				)
			}
		})
	}
}
