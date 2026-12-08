package grpcenv_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sollniss/dokime/x/grpcenv"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health/grpc_health_v1"

	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
)

func TestResponse_FailureNamesTheStep(t *testing.T) {
	tests := []struct {
		name string
		run  func(t *testing.T)
		want string
	}{
		{
			name: "Header",
			run: func(t *testing.T) {
				grpcenv.Wrap(t, &grpc_health_v1.HealthCheckResponse{}, nil).Header("x-key", "v")
			},
			want: "Header(x-key): assert: dokime has no record of the response metadata",
		},
		{
			name: "Trailer",
			run: func(t *testing.T) {
				grpcenv.Wrap(t, &grpc_health_v1.HealthCheckResponse{}, nil).Trailer("x-key", "v")
			},
			want: "Trailer(x-key): assert: dokime has no record of the response metadata",
		},
		{
			name: "Response",
			run: func(t *testing.T) {
				twoUpstreamEnv(t).Run(t, func(s *httpenv.Session) {
					s.App.GET("/check").Expect().Status(http.StatusOK)
					grpcenv.UpstreamFor(s, "primary").
						Calls("/grpc.health.v1.Health/Check").
						Response(0).
						Code(codes.NotFound)
				})
			},
			want: "Response(0).Code(NotFound): assert: expected status code NotFound, got OK",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			failed, out := dokimetest.FailedOutput(tt.run)
			if !failed {
				t.Fatal("expected the assertion to fail")
			}
			if !strings.Contains(out, tt.want) {
				t.Errorf("output does not contain %q:\n%s", tt.want, out)
			}
		})
	}
}
