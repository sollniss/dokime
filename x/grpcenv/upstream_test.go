package grpcenv_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/x/grpcenv"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/interop/grpc_testing"
	"google.golang.org/grpc/status"
)

type fakeHealth struct {
	grpc_health_v1.UnimplementedHealthServer

	serving bool
}

func (f *fakeHealth) Check(
	_ context.Context, req *grpc_health_v1.HealthCheckRequest,
) (*grpc_health_v1.HealthCheckResponse, error) {
	if !f.serving {
		return nil, status.Errorf(codes.NotFound, "unknown service %q", req.GetService())
	}
	return &grpc_health_v1.HealthCheckResponse{
		Status: grpc_health_v1.HealthCheckResponse_SERVING,
	}, nil
}

type fakeStreamer struct {
	grpc_testing.UnimplementedTestServiceServer

	count int
}

func (f *fakeStreamer) StreamingOutputCall(
	_ *grpc_testing.StreamingOutputCallRequest,
	stream grpc.ServerStreamingServer[grpc_testing.StreamingOutputCallResponse],
) error {
	for range f.count {
		if err := stream.Send(&grpc_testing.StreamingOutputCallResponse{}); err != nil {
			return err
		}
	}
	return nil
}

// callerApp calls the fake upstreams, so dokime records the calls through the
// normal path.
func callerApp(_ *testing.T, s *dokime.FactoryContext) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /check", func(w http.ResponseWriter, r *http.Request) {
		client := grpcenv.ClientFor(s, "primary", grpc_health_v1.NewHealthClient)
		if _, err := client.Check(
			r.Context(), &grpc_health_v1.HealthCheckRequest{Service: "svc"},
		); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusOK)
	})

	mux.HandleFunc("GET /check-secondary", func(w http.ResponseWriter, r *http.Request) {
		client := grpcenv.ClientFor(s, "secondary", grpc_health_v1.NewHealthClient)
		if _, err := client.Check(
			r.Context(), &grpc_health_v1.HealthCheckRequest{Service: "svc"},
		); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusOK)
	})

	return mux
}

// twoUpstreamEnv registers 2 upstreams with different implementations of the
// same service.
func twoUpstreamEnv(t *testing.T) *httpenv.Environment {
	t.Helper()
	env, err := httpenv.New(
		callerApp,
		grpcenv.WithUpstream("primary", func(r grpc.ServiceRegistrar) {
			grpc_health_v1.RegisterHealthServer(r, &fakeHealth{serving: true})
		}),
		grpcenv.WithUpstream("secondary", func(r grpc.ServiceRegistrar) {
			grpc_health_v1.RegisterHealthServer(r, &fakeHealth{serving: false})
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestUpstream_KeepsImplementationsApart(t *testing.T) {
	// The 2 upstreams have the same service and the same handle type, so
	// dokime must select an upstream by its name.
	twoUpstreamEnv(t).Run(t, func(s *httpenv.Session) {
		s.App.GET("/check").Expect().Status(http.StatusOK)
		s.App.GET("/check-secondary").Expect().Status(http.StatusBadGateway)

		grpcenv.UpstreamFor(s, "primary").Calls("/grpc.health.v1.Health/Check").
			Count(1).
			LastResponse().
			Code(codes.OK)

		grpcenv.UpstreamFor(s, "secondary").Calls("/grpc.health.v1.Health/Check").
			Count(1).
			LastResponse().
			Code(codes.NotFound)
	})
}

func TestRPCSet_AllGivesEachRPCWithIndex(t *testing.T) {
	twoUpstreamEnv(t).Run(t, func(s *httpenv.Session) {
		s.App.GET("/check").Expect().Status(http.StatusOK)
		s.App.GET("/check").Expect().Status(http.StatusOK)

		rpcs := grpcenv.UpstreamFor(s, "primary").Calls("*").Count(2)
		var indexes []int
		for i, rpc := range rpcs.All() {
			if rpc != rpcs.At(i) {
				t.Errorf("All gives %+v at index %d, At gives %+v", rpc, i, rpcs.At(i))
			}
			indexes = append(indexes, i)
		}
		if len(indexes) != 2 || indexes[0] != 0 || indexes[1] != 1 {
			t.Errorf("indexes = %v, want [0 1]", indexes)
		}
		for range rpcs.All() {
			break // A loop can stop early.
		}
	})
}

func TestUpstream_MatchesMethodPatterns(t *testing.T) {
	twoUpstreamEnv(t).Run(t, func(s *httpenv.Session) {
		s.App.GET("/check").Expect().Status(http.StatusOK)

		const name = "primary"
		core := dokime.CoreOf(s)
		grpcenv.UpstreamFor(core, name).Calls("/grpc.health.v1.Health/Check").Count(1) // exact method
		grpcenv.UpstreamFor(core, name).Calls("/grpc.health.v1.Health/*").Count(1)     // service
		grpcenv.UpstreamFor(core, name).Calls("*").Count(1)                            // everything
		grpcenv.UpstreamFor(core, name).Calls("unary *").Count(1)                      // arity
		grpcenv.UpstreamFor(core, name).Calls("stream *").None()                       // wrong arity
		grpcenv.UpstreamFor(core, name).Calls("/grpc.health.v1.Health/Watch").None()   // wrong method
		grpcenv.UpstreamFor(core, name).Calls("/other.Service/*").None()               // wrong service
	})
}

func TestUpstream_RecordsOneCallPerStream(t *testing.T) {
	const messages = 3

	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
		grpcenv.WithUpstream("items", func(r grpc.ServiceRegistrar) {
			grpc_testing.RegisterTestServiceServer(r, &fakeStreamer{count: messages})
		}),
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		client := grpcenv.ClientFor(s, "items", grpc_testing.NewTestServiceClient)
		if err = drainStream(s.Context(), client); err != nil {
			t.Fatal(err)
		}

		set := grpcenv.UpstreamFor(s, "items").Calls("stream *")
		set.Count(1)
		set.MessageCount(0, messages)
	})
}

func TestUpstream_ConcurrentRecording(t *testing.T) {
	// Run with -race. Each handler gets the client and records its RPC at the
	// same time.
	twoUpstreamEnv(t).Run(t, func(s *httpenv.Session) {
		const n = 8
		s.Concurrent(n, func(_ dokime.TestingT, s *httpenv.Session, _ int) *httpenv.DefaultResponse {
			return s.App.GET("/check").Expect().Status(http.StatusOK)
		})
		grpcenv.UpstreamFor(s, "primary").Calls("*").Count(n)
	})
}

func TestParseMethodPattern_RejectsInvalidPatterns(t *testing.T) {
	for _, pattern := range []string{"", "relative/path", "bogus /svc/Method"} {
		if _, err := grpcenv.ParseMethodPattern(pattern); err == nil {
			t.Errorf("expected %q to be rejected", pattern)
		}
	}
	for _, pattern := range []string{"*", "/svc/Method", "/svc/*", "unary *", "stream /svc/M"} {
		if _, err := grpcenv.ParseMethodPattern(pattern); err != nil {
			t.Errorf("expected %q to parse, got %v", pattern, err)
		}
	}
}

func TestUpstream_FailureShowsTheRPC(t *testing.T) {
	env := twoUpstreamEnv(t)

	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env.Run(t, func(s *httpenv.Session) {
			s.App.GET("/check").Expect().Status(http.StatusOK)
			grpcenv.UpstreamFor(s, "primary").Calls("*").Count(99)
		})
	})

	if !failed {
		t.Fatal("Count must fail the test")
	}
	for _, want := range []string{"unary", "/grpc.health.v1.Health/Check", "OK", "--- failed RPC ---"} {
		if !strings.Contains(out, want) {
			t.Errorf("failure output missing %q; got:\n%s", want, out)
		}
	}
}

func TestRPCSet_FailurePointsToCaller(t *testing.T) {
	env := twoUpstreamEnv(t)
	var line int

	_, out := dokimetest.FailedOutput(func(t *testing.T) {
		env.Run(t, func(s *httpenv.Session) {
			_, _, line, _ = runtime.Caller(0)
			grpcenv.UpstreamFor(s, "primary").Calls("*").Count(99)
		})
	})

	want := "upstream_test.go:" + strconv.Itoa(line+1) + ":"
	if !strings.Contains(out, want) {
		t.Errorf("failure output does not point to %q; got:\n%s", want, out)
	}
}

// clientStreamer has a bidirectional stream that ends at once, so a later Send
// of the application returns [io.EOF].
type clientStreamer struct {
	grpc_testing.UnimplementedTestServiceServer
}

func (clientStreamer) StreamingInputCall(
	stream grpc.ClientStreamingServer[grpc_testing.StreamingInputCallRequest, grpc_testing.StreamingInputCallResponse],
) error {
	var n int32
	for {
		_, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return stream.SendAndClose(&grpc_testing.StreamingInputCallResponse{AggregatedPayloadSize: n})
		}
		if err != nil {
			return err
		}
		n++
	}
}

func (clientStreamer) FullDuplexCall(
	grpc.BidiStreamingServer[grpc_testing.StreamingOutputCallRequest, grpc_testing.StreamingOutputCallResponse],
) error {
	return nil
}

func clientStreamerEnv(t *testing.T) *httpenv.Environment {
	t.Helper()
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
		grpcenv.WithUpstream("items", func(r grpc.ServiceRegistrar) {
			grpc_testing.RegisterTestServiceServer(r, clientStreamer{})
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestUpstream_RecordsClientStream(t *testing.T) {
	// The 1 message of the server ends a client stream RPC, so Recv never
	// returns [io.EOF].
	clientStreamerEnv(t).Run(t, func(s *httpenv.Session) {
		client := grpcenv.ClientFor(s, "items", grpc_testing.NewTestServiceClient)
		stream, openErr := client.StreamingInputCall(s.Context())
		if openErr != nil {
			t.Fatal(openErr)
		}
		for range 2 {
			if sendErr := stream.Send(&grpc_testing.StreamingInputCallRequest{}); sendErr != nil {
				t.Fatal(sendErr)
			}
		}
		if _, recvErr := stream.CloseAndRecv(); recvErr != nil {
			t.Fatal(recvErr)
		}

		set := grpcenv.UpstreamFor(s, "items").Calls("stream *")
		set.Count(1)
		rpc := set.At(0)
		if len(rpc.Sent) != 2 || len(rpc.Received) != 1 {
			t.Errorf("recorded sent=%d received=%d, want 2 and 1", len(rpc.Sent), len(rpc.Received))
		}
		if rpc.Status.Code() != codes.OK {
			t.Errorf("recorded status = %v, want OK", rpc.Status.Code())
		}
	})
}

func TestUpstream_SendAfterEndKeepsTheRecord(t *testing.T) {
	// The message of a Send after the end of the stream never reached the
	// server, so the record must not change.
	clientStreamerEnv(t).Run(t, func(s *httpenv.Session) {
		client := grpcenv.ClientFor(s, "items", grpc_testing.NewTestServiceClient)
		stream, openErr := client.FullDuplexCall(s.Context())
		if openErr != nil {
			t.Fatal(openErr)
		}
		if _, recvErr := stream.Recv(); !errors.Is(recvErr, io.EOF) {
			t.Fatalf("Recv: got %v, want io.EOF", recvErr)
		}
		set := grpcenv.UpstreamFor(s, "items").Calls("stream *")
		set.Count(1)
		rpc := set.At(0)

		if sendErr := stream.Send(&grpc_testing.StreamingOutputCallRequest{}); !errors.Is(sendErr, io.EOF) {
			t.Fatalf("Send after the end: got %v, want io.EOF", sendErr)
		}
		if len(rpc.Sent) != 0 {
			t.Errorf("the recorded RPC has %d sent messages, want 0", len(rpc.Sent))
		}
	})
}

func TestUpstream_RecordsACopyOfTheRequest(t *testing.T) {
	twoUpstreamEnv(t).Run(t, func(s *httpenv.Session) {
		client := grpcenv.ClientFor(s, "primary", grpc_health_v1.NewHealthClient)
		req := &grpc_health_v1.HealthCheckRequest{Service: "first"}
		if _, err := client.Check(s.Context(), req); err != nil {
			t.Fatal(err)
		}
		req.Service = "second"

		got := grpcenv.UpstreamFor(s, "primary").Calls("*").
			LastRequest[*grpc_health_v1.HealthCheckRequest]()
		if got.GetService() != "first" {
			t.Errorf("recorded request service = %q, want %q", got.GetService(), "first")
		}
	})
}

func TestUpstream_RecordsCanceledStream(t *testing.T) {
	// The application reads the first message of a server stream and then
	// cancels the context. The upstream records the stream as 1 RPC with the
	// code Canceled.
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
		grpcenv.WithUpstream("items", func(r grpc.ServiceRegistrar) {
			grpc_testing.RegisterTestServiceServer(r, &fakeStreamer{count: 3})
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *httpenv.Session) {
		client := grpcenv.ClientFor(s, "items", grpc_testing.NewTestServiceClient)
		ctx, cancel := context.WithCancel(s.Context())
		stream, callErr := client.StreamingOutputCall(ctx, &grpc_testing.StreamingOutputCallRequest{})
		if callErr != nil {
			t.Fatal(callErr)
		}
		if _, recvErr := stream.Recv(); recvErr != nil {
			t.Fatal(recvErr)
		}
		cancel()
		// grpc-go ends the stream in the background. Wait until the upstream
		// records it.
		up := grpcenv.UpstreamFor(s, "items")
		for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
			if up.Calls("stream *").Len() == 1 {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		up.Calls("stream *").Count(1).Response(0).Code(codes.Canceled)
	})
}

func TestWithUpstream_TakesOptionsOfDokimeAndOfGRPCEnv(t *testing.T) {
	intercepted := 0
	count := grpc.WithChainUnaryInterceptor(func(
		ctx context.Context, method string, req, reply any,
		cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption,
	) error {
		intercepted++
		return invoker(ctx, method, req, reply, cc, opts...)
	})
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
		grpcenv.WithUpstream("primary",
			func(r grpc.ServiceRegistrar) {
				grpc_health_v1.RegisterHealthServer(r, &fakeHealth{serving: true})
			},
			dokime.WithAliases("health"),
			grpcenv.WithUpstreamDialOptions(count),
		),
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *httpenv.Session) {
		// The alias of dokime resolves to the upstream.
		client := grpcenv.ClientFor(s, "health", grpc_health_v1.NewHealthClient)
		if _, callErr := client.Check(s.Context(), &grpc_health_v1.HealthCheckRequest{}); callErr != nil {
			t.Fatal(callErr)
		}
		if intercepted != 1 {
			t.Errorf("the interceptor of WithUpstreamDialOptions ran %d times, want 1", intercepted)
		}
		grpcenv.UpstreamFor(s, "primary").Calls("/grpc.health.v1.Health/Check").Count(1)
	})
}

func TestUpstreamOption_FailsForUpstreamOfOtherPackage(t *testing.T) {
	_, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
		httpenv.WithUpstream("api.example", http.NotFoundHandler(), grpcenv.WithUpstreamDialOptions()),
	)
	const want = "WithUpstreamDialOptions: the option works only with grpcenv.WithUpstream"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("err = %v, want %q", err, want)
	}
}
