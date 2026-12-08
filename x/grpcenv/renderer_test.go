package grpcenv_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/x/grpcenv"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health/grpc_health_v1"
)

func methodRenderer() grpcenv.FailureRenderer {
	return grpcenv.FailureRendererFunc(func(r *grpcenv.Response) string {
		return "\ncustom: " + r.Method + " " + r.Status.Code().String()
	})
}

func TestWithFailureRenderer_RendersWrap(t *testing.T) {
	env, err := grpcenv.New(serverFactory, grpcenv.WithFailureRenderer(methodRenderer()))
	if err != nil {
		t.Fatal(err)
	}
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env.Run(t, func(s *grpcenv.Session) {
			client := grpc_health_v1.NewHealthClient(s.App.Conn)
			s.Run("sub-test", func(_ *testing.T, s *grpcenv.Session) {
				s.Wrap(client.Check(s.Context(), unknown())).Code(codes.OK)
			})
		})
	})
	if !failed {
		t.Fatal("Code must fail the test")
	}
	if !strings.Contains(out, "custom: /grpc.health.v1.Health/Check NotFound") ||
		strings.Contains(out, "--- failed RPC ---") {
		t.Errorf("the failure must use the failure renderer:\n%s", out)
	}
}

func TestWithFailureRenderer_RendersUpstreamResponses(t *testing.T) {
	// The option also works in an HTTP environment.
	env, err := httpenv.New(callerApp,
		grpcenv.WithUpstream("primary", func(r grpc.ServiceRegistrar) {
			grpc_health_v1.RegisterHealthServer(r, &fakeHealth{serving: true})
		}),
		grpcenv.WithFailureRenderer(methodRenderer()),
	)
	if err != nil {
		t.Fatal(err)
	}
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env.Run(t, func(s *httpenv.Session) {
			s.App.GET("/check").Expect().Status(http.StatusOK)
			grpcenv.UpstreamFor(s, "primary").Calls(checkMethod).
				LastResponse().Code(codes.Internal)
		})
	})
	if !failed {
		t.Fatal("Code must fail the test")
	}
	if !strings.Contains(out, "custom: /grpc.health.v1.Health/Check OK") {
		t.Errorf("the failure must use the failure renderer:\n%s", out)
	}
}

func TestWithFailureRenderer_RendersCallSetFailures(t *testing.T) {
	env, err := httpenv.New(callerApp,
		grpcenv.WithUpstream("primary", func(r grpc.ServiceRegistrar) {
			grpc_health_v1.RegisterHealthServer(r, &fakeHealth{serving: true})
		}),
		grpcenv.WithFailureRenderer(methodRenderer()),
	)
	if err != nil {
		t.Fatal(err)
	}

	for name, assert := range map[string]func(s *httpenv.Session, resp *httpenv.DefaultResponse){
		"Count": func(s *httpenv.Session, _ *httpenv.DefaultResponse) {
			grpcenv.UpstreamFor(s, "primary").Calls(checkMethod).Count(2)
		},
		"SpanCalls": func(_ *httpenv.Session, resp *httpenv.DefaultResponse) {
			grpcenv.SpanCalls(resp.Span(), checkMethod).LastResponse().Code(codes.Internal)
		},
	} {
		t.Run(name, func(t *testing.T) {
			failed, out := dokimetest.FailedOutput(func(t *testing.T) {
				env.Run(t, func(s *httpenv.Session) {
					assert(s, s.App.GET("/check").Expect().Status(http.StatusOK))
				})
			})
			if !failed || !strings.Contains(out, "custom: /grpc.health.v1.Health/Check OK") {
				t.Errorf("failed = %v, want a failure with the output of the failure renderer:\n%s", failed, out)
			}
		})
	}
}

func TestWithFailureRenderer_NilKeepsDefault(t *testing.T) {
	env, err := grpcenv.New(serverFactory, grpcenv.WithFailureRenderer(nil))
	if err != nil {
		t.Fatal(err)
	}
	_, out := dokimetest.FailedOutput(func(t *testing.T) {
		env.Run(t, func(s *grpcenv.Session) {
			client := grpc_health_v1.NewHealthClient(s.App.Conn)
			s.Wrap(client.Check(s.Context(), unknown())).Code(codes.OK)
		})
	})
	if !strings.Contains(out, "--- failed RPC ---") {
		t.Errorf("the failure must use the default failure renderer:\n%s", out)
	}
}
