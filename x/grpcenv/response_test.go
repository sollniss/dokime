package grpcenv_test

import (
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/assertion"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/ext"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/x/grpcenv"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/interop/grpc_testing"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/protoadapt"
)

// PrefixExt is a response extension for the tests.
type PrefixExt[Self grpcenv.ResponseMixin] struct {
	*grpcenv.ResponseBase[Self]
}

// StatusPrefix checks that the status message starts with prefix.
func (e *PrefixExt[Self]) StatusPrefix(prefix string) Self {
	e.Response.T.Helper()
	if e.Chain.Failed() {
		return e.Owner
	}
	if !strings.HasPrefix(e.Response.Status.Message(), prefix) {
		e.Chain.Derive("StatusPrefix").Failf("assert", "status message %q has no prefix %q",
			e.Response.Status.Message(), prefix)
	}
	return e.Owner
}

// MyResp is a composite response type with an extension.
type MyResp struct {
	grpcenv.ResponseBase[*MyResp]
	PrefixExt[*MyResp]
}

// MyPtrResp embeds the extension as a pointer.
type MyPtrResp struct {
	grpcenv.ResponseBase[*MyPtrResp]
	*PrefixExt[*MyPtrResp]
}

// PtrBase embeds the base as a pointer, which is invalid.
type PtrBase struct {
	*grpcenv.ResponseBase[*PtrBase]
}

// WrongSelf embeds a base with another Self type.
type WrongSelf struct {
	grpcenv.ResponseBase[*MyResp]
}

// mySession is a custom session whose gRPC responses have the type *MyResp.
type mySession = grpcenv.ClientResponseSession[*MyResp, grpc_health_v1.HealthClient]

func newMyEnv(t *testing.T) *dokime.EnvironmentOf[*mySession] {
	t.Helper()
	env, err := grpcenv.NewWithClientResponse[*MyResp](serverFactory, grpc_health_v1.NewHealthClient)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestNewWithResponse_WrapReturnsResponseType(t *testing.T) {
	env, err := grpcenv.NewWithResponse[*MyResp](serverFactory)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *grpcenv.ResponseSession[*MyResp]) {
		client := grpc_health_v1.NewHealthClient(s.App.Conn)
		s.Wrap(client.Check(s.Context(), healthy())).
			Code(codes.OK).
			StatusPrefix("")
		s.Run("child", func(_ *testing.T, s *grpcenv.ResponseSession[*MyResp]) {
			s.Wrap(client.Check(s.Context(), unknown())).StatusPrefix("unknown")
		})
	})
}

// TestResponseBase_CheckTakesPayloadChecks uses MyResp, which has no mixin that
// reads the payload. So the response creates the JSON form of the message for
// the first payload check.
func TestResponseBase_CheckTakesPayloadChecks(t *testing.T) {
	env, err := grpcenv.NewWithResponse[*MyResp](serverFactory)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *grpcenv.ResponseSession[*MyResp]) {
		client := grpc_health_v1.NewHealthClient(s.App.Conn)
		var payloads []*assertion.Payload
		record := func(p *assertion.Payload) error {
			payloads = append(payloads, p)
			return nil
		}
		s.Wrap(client.Check(s.Context(), healthy())).
			Check(record, record).
			Check(grpcenv.ProtoEquals(serving())).
			Check(record)
		if len(payloads) != 3 || payloads[0] != payloads[1] || payloads[0] != payloads[2] {
			t.Fatalf("the checks got the payloads %v, want 3 times the same payload", payloads)
		}
		// protojson adds spaces that differ between builds.
		if got := strings.ReplaceAll(string(payloads[0].Body), " ", ""); got != `{"status":"SERVING"}` {
			t.Errorf("body = %s, want the JSON form of the message", got)
		}
	})

	failed, output := dokimetest.FailedOutput(func(t *testing.T) {
		env.Run(t, func(s *grpcenv.ResponseSession[*MyResp]) {
			client := grpc_health_v1.NewHealthClient(s.App.Conn)
			s.Wrap(client.Check(s.Context(), healthy())).
				Check(func(*assertion.Payload) error { return errors.New("payload failed") })
		})
	})
	if !failed || !strings.Contains(output, "Check: assert: payload failed") {
		t.Errorf("failed = %v, output:\n%s", failed, output)
	}
}

func healthy() *grpc_health_v1.HealthCheckRequest {
	return &grpc_health_v1.HealthCheckRequest{Service: "healthy"}
}

func unknown() *grpc_health_v1.HealthCheckRequest {
	return &grpc_health_v1.HealthCheckRequest{Service: "unknown"}
}

func serving() *grpc_health_v1.HealthCheckResponse {
	return &grpc_health_v1.HealthCheckResponse{Status: grpc_health_v1.HealthCheckResponse_SERVING}
}

// sliceStream is a server stream. It returns the messages, and then it
// returns the error of the stream.
type sliceStream[T any] struct {
	msgs []T
	err  error
}

func (s *sliceStream[T]) Recv() (T, error) {
	if len(s.msgs) == 0 {
		var zero T
		return zero, s.err
	}
	m := s.msgs[0]
	s.msgs = s.msgs[1:]
	return m, nil
}

func TestRPCsAs_WrapReturnsTheResponseType(t *testing.T) {
	newMyEnv(t).Run(t, func(s *mySession) {
		var got *grpc_health_v1.HealthCheckResponse
		s.Wrap(s.App.Check(s.Context(), healthy())).
			Code(codes.OK).
			StatusPrefix("").
			Check(grpcenv.ProtoEquals(serving())).
			As(&got)
		if got.GetStatus() != grpc_health_v1.HealthCheckResponse_SERVING {
			t.Errorf("As stored %v", got)
		}
	})
}

func TestRPCsAs_BindsPointerExtension(t *testing.T) {
	type ptrSession struct {
		dokime.SessionBase[*ptrSession]
		grpcenv.RPCsAs[*MyPtrResp]

		App grpc_health_v1.HealthClient
	}
	env, err := grpcenv.NewCustom(serverFactory,
		func(_ *testing.T, _ *dokime.FactoryContext, conn *grpc.ClientConn) *ptrSession {
			return &ptrSession{App: grpc_health_v1.NewHealthClient(conn)}
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *ptrSession) {
		s.Wrap(s.App.Check(s.Context(), healthy())).StatusPrefix("").Code(codes.OK)
	})
}

func TestRPCsAs_ExtensionAndBaseShareChain(t *testing.T) {
	env := newMyEnv(t)
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env.Run(t, func(s *mySession) {
			s.Wrap(s.App.Check(s.Context(), unknown())).
				StatusPrefix("permission").
				Code(codes.OK).
				Check(grpcenv.ProtoEquals(serving()))
		})
	})
	if !failed {
		t.Fatal("StatusPrefix must fail the test")
	}
	if n := strings.Count(out, "grpcenv:"); n != 1 {
		t.Errorf("want exactly 1 failure, got %d:\n%s", n, out)
	}
	for _, want := range []string{"StatusPrefix", "--- failed RPC ---", `NotFound: unknown service "unknown"`, "<nil>"} {
		if !strings.Contains(out, want) {
			t.Errorf("the failure must contain %q:\n%s", want, out)
		}
	}
}

func TestRPCsAs_BindsInSubTestsAndWorkers(t *testing.T) {
	msgs := []*grpc_testing.StreamingOutputCallResponse{
		{Payload: &grpc_testing.Payload{Body: []byte("a")}},
		{Payload: &grpc_testing.Payload{Body: []byte("b")}},
	}
	newMyEnv(t).Run(t, func(s *mySession) {
		s.Run("child", func(_ *testing.T, s *mySession) {
			var got []*grpc_testing.StreamingOutputCallResponse
			s.WrapServerStream(&sliceStream[*grpc_testing.StreamingOutputCallResponse]{msgs: msgs, err: io.EOF}, nil).
				Code(codes.OK).
				Count(2).
				StatusPrefix("").
				Check(grpcenv.ProtoSliceEquals(msgs)).
				As(&got)
			if len(got) != 2 || string(got[1].GetPayload().GetBody()) != "b" {
				t.Errorf("As stored %v", got)
			}
		})
		s.Concurrent(3, func(_ dokime.TestingT, s *mySession, _ int) *MyResp {
			return s.Wrap(s.App.Check(s.Context(), healthy())).Code(codes.OK)
		})
	})
}

func TestAs_StopsTheTest(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		run        func(t *testing.T)
	}{
		{"other type", "the message is *grpc_health_v1.HealthCheckResponse", func(t *testing.T) {
			var got *grpc_testing.SimpleResponse
			grpcenv.Wrap(t, serving(), nil).As(&got)
		}},
		{"no message", "the RPC returned no message: NotFound", func(t *testing.T) {
			var resp, got *grpc_health_v1.HealthCheckResponse
			grpcenv.Wrap(t, resp, status.Error(codes.NotFound, "gone")).As(&got)
		}},
		{"no pointer", "dest must be a non-nil pointer", func(t *testing.T) {
			var got *grpc_health_v1.HealthCheckResponse
			grpcenv.Wrap(t, serving(), nil).As(got)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			after := false
			failed, out := dokimetest.FailedOutput(func(t *testing.T) {
				tc.run(t)
				after = true
			})
			if !failed || after {
				t.Fatalf("As must fail the test and stop it: failed = %v, continued = %v", failed, after)
			}
			if !strings.Contains(out, tc.want) {
				t.Errorf("the failure must contain %q:\n%s", tc.want, out)
			}
		})
	}
}

func TestDetailAs_StoresDetailOfType(t *testing.T) {
	err := withDetails(t, &grpc_testing.SimpleResponse{}, &errdetails.ErrorInfo{Reason: "QUOTA"})
	var resp *grpc_health_v1.HealthCheckResponse
	var info *errdetails.ErrorInfo
	grpcenv.Wrap(t, resp, err).
		Code(codes.FailedPrecondition).
		DetailAs(&info)
	if info.GetReason() != "QUOTA" {
		t.Errorf("DetailAs stored %v", info)
	}
}

func TestDetailAs_StopsTheTest(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		run        func(t *testing.T)
	}{
		{"other type", "no detail of type *errdetails.ErrorInfo, the details are *grpc_testing.SimpleResponse",
			func(t *testing.T) {
				var resp *grpc_health_v1.HealthCheckResponse
				var info *errdetails.ErrorInfo
				grpcenv.Wrap(t, resp, withDetails(t, &grpc_testing.SimpleResponse{})).DetailAs(&info)
			}},
		{"no details", "the status OK has no details", func(t *testing.T) {
			var info *errdetails.ErrorInfo
			grpcenv.Wrap(t, serving(), nil).DetailAs(&info)
		}},
		{"no pointer", "dest must be a non-nil pointer", func(t *testing.T) {
			var resp *grpc_health_v1.HealthCheckResponse
			var info *errdetails.ErrorInfo
			grpcenv.Wrap(t, resp, withDetails(t, &errdetails.ErrorInfo{})).DetailAs(info)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			after := false
			failed, out := dokimetest.FailedOutput(func(t *testing.T) {
				tc.run(t)
				after = true
			})
			if !failed || after {
				t.Fatalf("DetailAs must fail the test and stop it: failed = %v, continued = %v", failed, after)
			}
			if !strings.Contains(out, tc.want) {
				t.Errorf("the failure must contain %q:\n%s", tc.want, out)
			}
		})
	}
}

// withDetails returns a FailedPrecondition error with the details.
func withDetails(t *testing.T, details ...protoadapt.MessageV1) error {
	t.Helper()
	st, err := status.New(codes.FailedPrecondition, "rejected").WithDetails(details...)
	if err != nil {
		t.Fatal(err)
	}
	return st.Err()
}

func TestCount_FailsOnMismatch(t *testing.T) {
	msgs := []*grpc_testing.StreamingOutputCallResponse{{}}
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		stream := &sliceStream[*grpc_testing.StreamingOutputCallResponse]{
			msgs: msgs, err: status.Error(codes.Aborted, "gone"),
		}
		grpcenv.WrapServerStream(t, stream, nil).
			Count(2).
			Code(codes.OK)
	})
	if !failed {
		t.Fatal("Count must fail the test")
	}
	if n := strings.Count(out, "grpcenv:"); n != 1 {
		t.Errorf("want exactly 1 failure, got %d:\n%s", n, out)
	}
	for _, want := range []string{"Count(2)", "Aborted: gone", "messages: 1"} {
		if !strings.Contains(out, want) {
			t.Errorf("the failure must contain %q:\n%s", want, out)
		}
	}

	if !dokimetest.Failed(func(t *testing.T) {
		grpcenv.Wrap(t, serving(), nil).Count(1)
	}) {
		t.Error("Count on a unary response must fail the test")
	}
}

func TestCheck_RunsOnFailedRPC(t *testing.T) {
	ran := false
	failed := dokimetest.Failed(func(t *testing.T) {
		var resp *grpc_health_v1.HealthCheckResponse
		grpcenv.Wrap(t, resp, status.Error(codes.PermissionDenied, "no")).
			Check(func(r *grpcenv.Response) error {
				ran = true
				if r.HasMessage() {
					return errors.New("a failed RPC must have no message")
				}
				return nil
			}).
			Code(codes.PermissionDenied)
	})
	if failed || !ran {
		t.Fatalf("failed = %v, ran = %v: Check must run on a failed RPC and pass", failed, ran)
	}
}

func TestNewWithResponse_InvalidResponseTypeReturnsError(t *testing.T) {
	for name, newEnv := range map[string]func() error{
		"NewWithResponse": func() error {
			_, err := grpcenv.NewWithResponse[*PtrBase](serverFactory)
			return err
		},
		"NewWithClientResponse": func() error {
			_, err := grpcenv.NewWithClientResponse[*WrongSelf](serverFactory, grpc_health_v1.NewHealthClient)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			err := newEnv()
			if err == nil || !strings.Contains(err.Error(), "no embedded field of type grpcenv.ResponseBase") {
				t.Fatalf("err = %v, want the error of the response type", err)
			}
		})
	}
}

func TestRPCsAs_InvalidResponseTypePanics(t *testing.T) {
	// dokime binds the mixin before the test body runs.
	type ptrBaseSession struct {
		dokime.SessionBase[*ptrBaseSession]
		grpcenv.RPCsAs[*PtrBase]
	}
	type wrongSelfSession struct {
		dokime.SessionBase[*wrongSelfSession]
		grpcenv.RPCsAs[*WrongSelf]
	}
	for _, tc := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"pointer base", func(t *testing.T) {
			env, err := grpcenv.NewCustom(serverFactory,
				func(*testing.T, *dokime.FactoryContext, *grpc.ClientConn) *ptrBaseSession { return &ptrBaseSession{} })
			if err != nil {
				t.Fatal(err)
			}
			env.Run(t, func(*ptrBaseSession) { t.Error("the body must not run") })
		}},
		{"wrong self", func(t *testing.T) {
			env, err := grpcenv.NewCustom(serverFactory,
				func(*testing.T, *dokime.FactoryContext, *grpc.ClientConn) *wrongSelfSession {
					return &wrongSelfSession{}
				})
			if err != nil {
				t.Fatal(err)
			}
			env.Run(t, func(*wrongSelfSession) { t.Error("the body must not run") })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				msg, _ := recover().(string)
				if !strings.Contains(msg, "no embedded field of type grpcenv.ResponseBase") {
					t.Errorf("panic = %q", msg)
				}
			}()
			tc.run(t)
		})
	}
}

// BodyExt is an extension of each protocol for the tests. It reads the JSON
// form of the message through ext.MixinBase.
type BodyExt[Self any] struct {
	*ext.MixinBase[Self]
}

// BodyContains checks that the JSON form of the message contains part.
func (e *BodyExt[Self]) BodyContains(part string) Self {
	e.Payload.T.Helper()
	if e.Chain.Failed() {
		return e.Owner
	}
	if !strings.Contains(string(e.Payload.Body), part) {
		e.Chain.Derive("BodyContains").Failf("assert", "%s has no %q", e.Payload.Body, part)
	}
	return e.Owner
}

// neutralResp embeds an extension of each protocol.
type neutralResp struct {
	grpcenv.ResponseBase[*neutralResp]
	BodyExt[*neutralResp]
}

func TestMixinBase_ReadsProtoJSON(t *testing.T) {
	// The body has the zero values. The extension shares the chain of the
	// response.
	type neutralSession struct {
		dokime.SessionBase[*neutralSession]
		grpcenv.RPCsAs[*neutralResp]

		App grpc_health_v1.HealthClient
	}
	env, err := grpcenv.NewCustom(serverFactory,
		func(_ *testing.T, _ *dokime.FactoryContext, conn *grpc.ClientConn) *neutralSession {
			return &neutralSession{App: grpc_health_v1.NewHealthClient(conn)}
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *neutralSession) {
		s.Wrap(s.App.Check(s.Context(), healthy())).
			Code(codes.OK).
			BodyContains(`"status"`).
			BodyContains(`"SERVING"`)

		msgs := []*grpc_testing.StreamingOutputCallResponse{{}, {}}
		s.WrapServerStream(&sliceStream[*grpc_testing.StreamingOutputCallResponse]{msgs: msgs, err: io.EOF}, nil).
			BodyContains(`[{`).
			BodyContains(`"payload":null`)
	})

	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env.Run(t, func(s *neutralSession) {
			s.Wrap(s.App.Check(s.Context(), unknown())).
				BodyContains("SERVING").
				Code(codes.OK)
		})
	})
	if !failed {
		t.Fatal("BodyContains must fail the test")
	}
	if n := strings.Count(out, "grpcenv:"); n != 1 || !strings.Contains(out, "--- failed RPC ---") {
		t.Errorf("want 1 failure with the RPC dump, got:\n%s", out)
	}
}

func TestWrap_NilErrorIsOK(t *testing.T) {
	r := grpcenv.Wrap(t, &grpc_testing.SimpleResponse{}, nil)
	if r.Response.Status == nil {
		t.Fatal("Wrap(t, resp, nil).Response.Status must not be nil")
	}
	if r.Response.Status.Code() != codes.OK {
		t.Fatalf("expected OK, got %v", r.Response.Status.Code())
	}
}

func TestResponse_StopsAfterFirstFailure(t *testing.T) {
	checkRan := false
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		var resp *grpc_testing.SimpleResponse
		grpcenv.Wrap(t, resp, status.Error(codes.NotFound, "no such thing")).
			Code(codes.OK).
			StatusMessage("").
			Check(func(*grpcenv.Response) error {
				checkRan = true
				return nil
			})
	})
	if !failed {
		t.Fatal("Code must fail the test")
	}
	if checkRan {
		t.Error("the check must not run after a failed assertion")
	}
	if n := strings.Count(out, "grpcenv:"); n != 1 {
		t.Errorf("want exactly 1 failure, got %d:\n%s", n, out)
	}
}

func TestStatusMessage_ComparesTheMessage(t *testing.T) {
	err := status.Error(codes.NotFound, "unknown service")
	if dokimetest.Failed(func(t *testing.T) {
		grpcenv.Wrap(t, (*grpc_health_v1.HealthCheckResponse)(nil), err).StatusMessage("unknown service")
	}) {
		t.Error("StatusMessage with the same message must pass")
	}
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		grpcenv.Wrap(t, (*grpc_health_v1.HealthCheckResponse)(nil), err).StatusMessage("other")
	})
	if !failed || !strings.Contains(out, `expected status message "other", got "unknown service"`) {
		t.Errorf("StatusMessage with another message must fail:\n%s", out)
	}
}

func TestProtoEquals_FailedRPCShowsStatus(t *testing.T) {
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		var resp *grpc_testing.SimpleResponse
		grpcenv.Wrap(t, resp, status.Error(codes.NotFound, "no such thing")).
			Check(grpcenv.ProtoEquals(&grpc_testing.SimpleResponse{}))
	})
	if !failed {
		t.Fatal("ProtoEquals on a failed RPC without a message must fail")
	}
	if !strings.Contains(out, "no message to compare: the RPC failed with NotFound") {
		t.Errorf("the failure must show the status of the RPC:\n%s", out)
	}
}

func TestNewRPCsAs_WrapsForDefaultSession(t *testing.T) {
	twoUpstreamEnv(t).Run(t, func(s *httpenv.Session) {
		client := grpcenv.ClientFor(s, "primary", grpc_health_v1.NewHealthClient)
		rpc := grpcenv.NewRPCsAs(s)
		rpc.Wrap(client.Check(s.Context(), healthy())).
			Code(codes.OK).
			Check(grpcenv.ProtoEquals(serving()))
		rpc.GRPCUpstream("primary").Calls(checkMethod).Count(1)
	})
}

func TestNewRPCsAs_NilSessionPanics(t *testing.T) {
	defer func() {
		if msg, _ := recover().(string); !strings.Contains(msg, "requires a session") {
			t.Errorf("panic = %q", msg)
		}
	}()
	grpcenv.NewRPCsAs(nil)
}
