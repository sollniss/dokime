package grpcenv

import (
	"context"
	"fmt"
	"slices"
	"sync"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/ext"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// UpstreamOf is the handle of a session for a registered fake gRPC upstream.
// R is the response type of [UpstreamOf.Calls]. [Upstream] is the handle with
// the response type [*DefaultResponse].
type UpstreamOf[R ResponseMixin] struct {
	s    *dokime.Core
	name string
}

// Upstream is the upstream handle with the response type [*DefaultResponse].
type Upstream = UpstreamOf[*DefaultResponse]

// UpstreamFor returns the handle of the fake gRPC upstream with the given
// name. The calls of the handle have the response type [*DefaultResponse].
// [RPCsAs.GRPCUpstream] keeps the response type of the session.
func UpstreamFor(s dokime.Session, name string) *Upstream {
	core := dokime.CoreOf(s)
	return &Upstream{s: core, name: name}
}

// Calls returns the recorded RPCs to this upstream that match the method
// pattern of [ParseMethodPattern].
func (u *UpstreamOf[R]) Calls(pattern string) *RPCSetOf[R] {
	u.s.Reporter().Helper()
	return rpcs[R](u.s, u.name, pattern)
}

// On adds a rule for the RPCs to this upstream that match the method pattern
// of [ParseMethodPattern]. The upstream tries the newest rule first, and the
// fake service last. The rules of a sub-session end with the sub-session. If
// the pattern is invalid, On panics.
//
// Until a method such as [UpstreamRule.Respond] gives the rule a response, each
// RPC that the rule matches fails with codes.Unavailable. For a stream RPC,
// only [UpstreamRule.ReturnError] applies.
func (u *UpstreamOf[R]) On(pattern string) *UpstreamRule {
	u.s.Reporter().Helper()
	m, err := ParseMethodPattern(pattern)
	if err != nil {
		panic(err.Error())
	}
	rules := rulesOf(u.s, ConnFor(u.s, u.name))
	//nolint:errcheck,forcetypeassert // ParseMethodPattern returns only a methodMatcher.
	mm := m.(methodMatcher)
	r := &UpstreamRule{matcher: mm, owner: u.s.ID()}
	rules.add(r)
	u.s.T().Cleanup(func() { rules.remove(r) })
	return r
}

// UnaryFunc answers a unary RPC.
type UnaryFunc func(ctx context.Context, req proto.Message) (proto.Message, error)

// UpstreamRule is a rule of a fake gRPC upstream: a response for the RPCs that
// match a pattern. Each method that sets the response replaces the response
// that the rule had before.
type UpstreamRule struct {
	matcher methodMatcher
	// owner is the ID of the session that added the rule. The rule answers
	// only the RPCs of that session and its sub-sessions, so parallel sibling
	// sub-sessions do not see the rules of each other.
	owner string

	mu     sync.Mutex
	msg    proto.Message
	handle UnaryFunc
	wrap   func(ctx context.Context, req proto.Message, next UnaryFunc) (proto.Message, error)
	err    error
	limit  int
	used   int
}

// Respond answers each RPC that the rule matches with a copy of msg. The type
// of msg must be the response type of the method.
func (r *UpstreamRule) Respond(msg proto.Message) *UpstreamRule {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.msg, r.handle, r.wrap, r.err = msg, nil, nil, nil
	return r
}

// Handle answers each RPC that the rule matches with the result of fn. If fn
// is nil, Handle panics.
func (r *UpstreamRule) Handle(fn UnaryFunc) *UpstreamRule {
	if fn == nil {
		panic("grpcenv: rule: Handle: fn must not be nil")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.msg, r.handle, r.wrap, r.err = nil, fn, nil, nil
	return r
}

// Wrap answers each RPC that the rule matches with the result of fn. The next
// function answers the RPC from the older rules and then the fake service. If
// fn is nil, Wrap panics.
func (r *UpstreamRule) Wrap(
	fn func(ctx context.Context, req proto.Message, next UnaryFunc) (proto.Message, error),
) *UpstreamRule {
	if fn == nil {
		panic("grpcenv: rule: Wrap: fn must not be nil")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.msg, r.handle, r.wrap, r.err = nil, nil, fn, nil
	return r
}

// ReturnError fails each RPC that the rule matches with err. Give it an error
// with a gRPC status, for example status.Error(codes.Unavailable, "down"). For
// a stream RPC, the stream does not open.
func (r *UpstreamRule) ReturnError(err error) *UpstreamRule {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.msg, r.handle, r.wrap, r.err = nil, nil, nil, err
	return r
}

// Times limits the rule to the next n RPCs that match the rule. Later RPCs go
// to the older rules and the fake service. If n is less than 1, Times panics.
func (r *UpstreamRule) Times(n int) *UpstreamRule {
	if n <= 0 {
		panic(fmt.Sprintf("grpcenv: rule: Times: n must be positive, got %d", n))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.limit = n
	return r
}

func (r *UpstreamRule) matches(method string, kind RPCKind) bool {
	return r.matcher.MatchCall(&dokime.Call{Op: string(kind), Route: method, Exchange: &RPC{}})
}

// claim counts 1 use of the rule. If [UpstreamRule.Times] allows no more uses,
// claim reports false.
func (r *UpstreamRule) claim() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.limit > 0 && r.used >= r.limit {
		return false
	}
	r.used++
	return true
}

// respond returns the result of the rule for a unary RPC. For
// [UpstreamRule.Respond], the result is the message of the rule itself, so the
// caller must not change it.
func (r *UpstreamRule) respond(ctx context.Context, req proto.Message, next UnaryFunc) (proto.Message, error) {
	r.mu.Lock()
	msg, handle, wrap, err := r.msg, r.handle, r.wrap, r.err
	r.mu.Unlock()
	switch {
	case err != nil:
		return nil, err
	case msg != nil:
		return msg, nil
	case handle != nil:
		return handle(ctx, req)
	case wrap != nil:
		return wrap(ctx, req, next)
	default:
		return nil, status.Errorf(codes.Unavailable,
			"grpcenv: the rule %s has no response", r.matcher.String())
	}
}

func (r *UpstreamRule) streamError() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return r.err
	}
	return status.Errorf(codes.Unavailable,
		"grpcenv: the rule %s answers a stream RPC only with ReturnError", r.matcher.String())
}

// ruleList holds the rules of 1 upstream in 1 test tree. A change never writes
// into the underlying array of the old slice, so the snapshot method returns
// the slice without a copy.
type ruleList struct {
	mu    sync.Mutex
	rules []*UpstreamRule
}

func (l *ruleList) add(r *UpstreamRule) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rules = append(slices.Clip(l.rules), r)
}

func (l *ruleList) remove(r *UpstreamRule) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rules = slices.DeleteFunc(slices.Clone(l.rules), func(x *UpstreamRule) bool { return x == r })
}

// snapshot returns the current rules. The caller must not change the slice.
func (l *ruleList) snapshot() []*UpstreamRule {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.rules
}

// upstreamRules holds the rules of each fake upstream of 1 session tree, by
// the connection to the upstream. Each tree opens its own connections, so the
// rules of a test do not apply to other tests.
type upstreamRules struct {
	mu    sync.Mutex
	lists map[*grpc.ClientConn]*ruleList
}

func newUpstreamRules(*dokime.Core) *upstreamRules {
	return &upstreamRules{lists: make(map[*grpc.ClientConn]*ruleList)}
}

func (ur *upstreamRules) set(conn *grpc.ClientConn, l *ruleList) {
	ur.mu.Lock()
	defer ur.mu.Unlock()
	ur.lists[conn] = l
}

// rulesOf returns the rules of the upstream with the connection conn in the
// session tree of s.
func rulesOf(s *dokime.Core, conn *grpc.ClientConn) *ruleList {
	ur := ext.TreeValue(s, newUpstreamRules)
	ur.mu.Lock()
	defer ur.mu.Unlock()
	l, ok := ur.lists[conn]
	if !ok {
		l = &ruleList{}
		ur.lists[conn] = l
	}
	return l
}

// answerUnary answers a unary RPC of the session from the rules, newest first,
// and then from invoke, which calls the fake service.
func answerUnary(
	ctx context.Context, session *dokime.Core, rules []*UpstreamRule, method string, req, reply any,
	invoke func(ctx context.Context, req, reply any) error,
) error {
	var dispatch func(ctx context.Context, req, reply any, below int) error
	dispatch = func(ctx context.Context, req, reply any, below int) error {
		for i := below - 1; i >= 0; i-- {
			rule := rules[i]
			if !ext.Within(session, rule.owner) || !rule.matches(method, KindUnary) || !rule.claim() {
				continue
			}
			next := func(ctx context.Context, req proto.Message) (proto.Message, error) {
				out := newReply(reply)
				if err := dispatch(ctx, req, out, i); err != nil {
					return nil, err
				}
				return out, nil
			}
			reqMsg, _ := req.(proto.Message)
			resp, err := rule.respond(ctx, reqMsg, next)
			if err != nil {
				return err
			}
			return storeReply(reply, resp, rule)
		}
		return invoke(ctx, req, reply)
	}
	return dispatch(ctx, req, reply, len(rules))
}

// newReply returns an empty message of the type of reply.
func newReply(reply any) proto.Message {
	m, ok := reply.(proto.Message)
	if !ok {
		return nil
	}
	return m.ProtoReflect().New().Interface()
}

func storeReply(reply any, resp proto.Message, rule *UpstreamRule) error {
	dst, ok := reply.(proto.Message)
	if !ok || !validMessage(resp) {
		return status.Errorf(codes.Internal, "grpcenv: the rule %s returned no message", rule.matcher.String())
	}
	if dst.ProtoReflect().Descriptor() != resp.ProtoReflect().Descriptor() {
		return status.Errorf(codes.Internal, "grpcenv: the rule %s returned %T, the method returns %T",
			rule.matcher.String(), resp, reply)
	}
	proto.Reset(dst)
	proto.Merge(dst, resp)
	return nil
}

// streamRuleError returns the error of the newest rule of the session that
// matches a stream RPC, or nil.
func streamRuleError(session *dokime.Core, rules []*UpstreamRule, method string) error {
	for _, rule := range slices.Backward(rules) {
		if ext.Within(session, rule.owner) && rule.matches(method, KindStream) && rule.claim() {
			return rule.streamError()
		}
	}
	return nil
}
