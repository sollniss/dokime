//go:build bench

package httpenv_test

import (
	"io"
	"net/http"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/internal/benchtest"
)

// The tests in this file are benchmarks. Run them with:
//
//	go test -C httpenv -tags bench -run '^TestBench_' -count 6

// benchApp answers each request with 200. With a target URL, it calls the
// target before it answers.
func benchApp(target string) func(*testing.T, *dokime.FactoryContext) http.Handler {
	return func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
		client := httpenv.EgressClientFor(s)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if target != "" {
				req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, target, nil)
				resp, err := client.Do(req)
				if err != nil {
					http.Error(w, err.Error(), http.StatusBadGateway)
					return
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			}
			_, _ = io.WriteString(w, "ok")
		})
	}
}

func benchUpstream() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"id":"ch_1"}`)
	})
}

func newBenchEnv(t *testing.T, target string, opts ...dokime.EnvironmentOption) *httpenv.Environment {
	t.Helper()
	opts = append(opts, httpenv.WithUpstream("pay.example", benchUpstream()))
	env, err := httpenv.New(benchApp(target), opts...)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

var benchModes = []struct { //nolint:gochecknoglobals // A read-only table.
	name string
	opts []dokime.EnvironmentOption
}{
	{"TCP", nil},
	{"InProcess", []dokime.EnvironmentOption{httpenv.WithInProcessTransport()}},
	{"TLS", []dokime.EnvironmentOption{httpenv.WithTLS()}},
}

func TestBench_Request(t *testing.T) {
	for _, m := range benchModes {
		env := newBenchEnv(t, "", m.opts...)
		env.Run(t, func(s *httpenv.Session) {
			benchtest.Run(t, "Request/"+m.name, func(b *testing.B) {
				for b.Loop() {
					s.App.GET("/").Expect().Status(http.StatusOK)
				}
			})
		})
	}
}

func TestBench_Egress(t *testing.T) {
	for _, scheme := range []string{"http", "https"} {
		env := newBenchEnv(t, scheme+"://pay.example/charges", httpenv.WithInProcessTransport())
		env.Run(t, func(s *httpenv.Session) {
			benchtest.Run(t, "Egress/"+scheme, func(b *testing.B) {
				for b.Loop() {
					s.App.GET("/").Expect().Status(http.StatusOK)
				}
			})
		})
	}
}

func TestBench_Test(t *testing.T) {
	// 1 iteration is a whole test:
	//   - the session
	//   - the app server
	//   - 1 request with 1 egress call
	//   - the end of the test
	for _, m := range benchModes {
		env := newBenchEnv(t, "https://pay.example/charges", m.opts...)
		benchtest.Run(t, "Test/"+m.name, func(b *testing.B) {
			for b.Loop() {
				t.Run("run", func(t *testing.T) {
					env.Run(t, func(s *httpenv.Session) {
						s.App.GET("/").Expect().Status(http.StatusOK)
					})
				})
			}
		})
	}
}
