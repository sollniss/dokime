package engine

import (
	"context"
	"reflect"
	"strconv"
	"sync"
	"sync/atomic"
)

// Session is the engine state of 1 test, sub-session, or worker. C is the core
// type that embeds Session. Copy a Session only for a worker. Then call
// [Rebind] on the copy.
type Session[C any] struct {
	// owner is the core that embeds the session.
	owner *C
	// tree is the state that all sessions of the same top-level test share.
	tree *Tree[C]
	// values holds the values of protocol packages. A worker shares the
	// values of its parent session.
	values *Values
	// id is the ID of the session in its session tree.
	id string
	// typed holds the session that the test body receives. The environment
	// sets it after the factory returns, but a goroutine that the factory
	// started can already read it, so the access is atomic. The value is
	// behind a pointer, and a worker gets its own slot in Rebind, so no copy of
	// a session copies the atomic value.
	typed *atomic.Value
	// sessionType is the type of the sessions of the environment.
	sessionType reflect.Type
	// upstreams is the namespace of the upstreams of the environment.
	upstreams *Upstreams
	// parent is the session of the parent test, or nil for a top-level test.
	// A worker shares the parent of the session that started it.
	parent *Session[C]
	// base is the context of the test without the session. A worker shares
	// the base context of its parent session. endBase cancels base.
	base    context.Context
	endBase context.CancelFunc
	// labels holds only the profiler labels of base, or it is nil if base
	// has no labels. A worker shares the labels of its parent session. See
	// [labelsOf].
	labels context.Context
	// task is the task of the session in the execution trace, or nil if no
	// trace ran when the session started. A worker shares the task of its
	// parent session. See [StartSessionTask].
	task *task
	// end holds the functions of [AtEnd]. A worker shares it.
	end *endList
}

// InitBase creates the base context of s from t.Context() of the test of s
// and returns it. The base context gets the values of tctx, but not its
// cancellation. Go cancels t.Context() before the first cleanup, but the
// AfterEach hooks can run in a cleanup. [EndBase] cancels the base context.
func InitBase[C any](tctx context.Context, s *Session[C]) context.Context {
	//nolint:gosec // EndBase calls endBase when the session ends.
	s.base, s.endBase = context.WithCancel(context.WithoutCancel(tctx))
	s.labels = labelsOf(tctx)
	return s.base
}

// Base returns the base context of s.
func Base[C any](s *Session[C]) context.Context { return s.base }

// EndBase cancels the base context of s. A worker shares the base context of
// its parent, so only the session that called [InitBase] calls EndBase.
// EndBase also ends the tasks of s and of the spans of s in the execution
// trace.
func EndBase[C any](s *Session[C]) {
	if s.endBase != nil {
		s.endBase()
	}
	endTasks(s)
}

func (s *Session[C]) session() *Session[C] { return s }

// Carrier is a type that embeds a [Session].
type Carrier[C any] interface {
	session() *Session[C]
}

// Of returns the [Session] that c embeds. c must not be nil.
func Of[C any](c Carrier[C]) *Session[C] { return c.session() }

// Tree is the state that all sessions of 1 top-level test share.
type Tree[C any] struct {
	root   *Session[C]
	values Values
	// active is the core of the sub-session at the lowest level that runs now.
	// For parallel sub-sessions, active holds the parent session.
	active   atomic.Pointer[C]
	sessions sync.Map // ID string to *Session[C].
	nextID   atomic.Uint64
	nextSpan atomic.Uint64
	// spans holds the tasks of the spans in the execution trace.
	spans spanTasks

	// newNetwork creates the network of the tree on the first call of
	// [NetworkOf]. It gets the core of the top-level test.
	newNetwork func(root *C) *Network[C]
	netOnce    sync.Once
	net        *Network[C]
}

// RootConfig holds the values of the environment for the session of a
// top-level test.
type RootConfig[C any] struct {
	// SessionType is the type of the sessions of the environment.
	SessionType reflect.Type
	// Upstreams is the namespace of the upstreams of the environment.
	Upstreams *Upstreams
	// NewNetwork creates the network of the tree when a package first needs
	// it. It gets the core of the top-level test.
	NewNetwork func(root *C) *Network[C]
}

// InitRoot initializes s as the session of a top-level test, with a new
// session tree.
func InitRoot[C any](s *Session[C], owner *C, cfg RootConfig[C]) {
	s.owner = owner
	s.tree = &Tree[C]{root: s, newNetwork: cfg.NewNetwork}
	s.typed = new(atomic.Value)
	s.values = &Values{}
	s.end = &endList{}
	s.sessionType = cfg.SessionType
	s.upstreams = cfg.Upstreams
	s.tree.register(s)
}

// InitChild initializes s as the session of a sub-session of parent. s gets its
// own values and an ID in the tree of parent.
func InitChild[C any](s *Session[C], owner *C, parent *Session[C]) {
	s.owner = owner
	s.tree = parent.tree
	s.typed = new(atomic.Value)
	s.values = &Values{}
	s.end = &endList{}
	s.sessionType = parent.sessionType
	s.upstreams = parent.upstreams
	s.parent = parent
	if s.tree != nil {
		s.tree.register(s)
	}
}

// Rebind sets the owner of s, a copy of the session of the parent of a
// worker. The copy shares the tree, the values, and the ID of the parent. It
// gets its own slot for the typed session of the worker.
func Rebind[C any](s *Session[C], owner *C) {
	s.owner = owner
	s.typed = new(atomic.Value)
}

func (tr *Tree[C]) register(s *Session[C]) {
	s.id = strconv.FormatUint(tr.nextID.Add(1), 10)
	tr.sessions.Store(s.id, s)
}

// Owner returns the core that embeds s.
func Owner[C any](s *Session[C]) *C { return s.owner }

// ID returns the ID of s in its session tree. If s is in no tree, ID returns
// "".
func ID[C any](s *Session[C]) string { return s.id }

// Within reports whether a session with the ID id is s or a session that s
// descends from. A worker has the ID of the session that started it, so a
// worker is within that session. A session in no tree has an empty id. Such
// a session does not know its sub-sessions, so every session is within it. If s
// is nil, the caller does not know the session, so Within returns true.
func Within[C any](s *Session[C], id string) bool {
	if id == "" || s == nil {
		return true
	}
	for ; s != nil; s = s.parent {
		if s.id == id {
			return true
		}
	}
	return false
}

// SetActive marks c as the core of the sub-session at the lowest level that runs
// now. If s is in no tree, SetActive does nothing.
func SetActive[C any](s *Session[C], c *C) {
	if s.tree != nil {
		s.tree.active.Store(c)
	}
}

// Active returns the core from [SetActive] in the tree of s. If s is in no
// tree, or no core is active, Active returns nil.
func Active[C any](s *Session[C]) *C {
	if s == nil || s.tree == nil {
		return nil
	}
	return s.tree.active.Load()
}

// Lookup returns the session with the ID in the tree of s.
func Lookup[C any](s *Session[C], id string) (*Session[C], bool) {
	if s == nil || s.tree == nil {
		return nil, false
	}
	v, ok := s.tree.sessions.Load(id)
	if !ok {
		return nil, false
	}
	return v.(*Session[C]), true //nolint:errcheck // The tree only stores sessions.
}

// Typed returns the session that the test body of s receives, or nil.
func Typed[C any](s *Session[C]) any {
	if s.typed == nil {
		return nil
	}
	return s.typed.Load()
}

// SetTyped sets the session that the test body of s receives.
// InitRoot or InitChild must have initialized s.
func SetTyped[C any](s *Session[C], typed any) { s.typed.Store(typed) }

// SessionType returns the type of the sessions of the environment of s, or
// nil.
func SessionType[C any](s *Session[C]) reflect.Type { return s.sessionType }

// SessionValues returns the values of s.
func SessionValues[C any](s *Session[C]) *Values { return s.values }

// endList holds the functions of [AtEnd] of 1 session. A worker shares the
// list of its parent session.
type endList struct {
	mu  sync.Mutex
	fns []func()
}

// AtEnd adds a function that [RunEnd] calls when the session s ends.
func AtEnd[C any](s *Session[C], fn func()) {
	if s.end == nil {
		return
	}
	s.end.mu.Lock()
	s.end.fns = append(s.end.fns, fn)
	s.end.mu.Unlock()
}

// RunEnd calls the functions of [AtEnd] of s, in the order of the calls.
func RunEnd[C any](s *Session[C]) {
	if s.end == nil {
		return
	}
	s.end.mu.Lock()
	fns := s.end.fns
	s.end.fns = nil
	s.end.mu.Unlock()
	for _, fn := range fns {
		fn()
	}
}

// TreeValues returns the values of the session tree of s. If s is in no tree,
// TreeValues returns nil.
func TreeValues[C any](s *Session[C]) *Values {
	if s.tree == nil {
		return nil
	}
	return &s.tree.values
}

// TreeRoot returns the core of the top-level test of s. If s is in no tree,
// TreeRoot returns nil.
func TreeRoot[C any](s *Session[C]) *C {
	if s.tree == nil {
		return nil
	}
	return s.tree.root.owner
}

// spanCounter gives a new ID to each span of a session that is in no session
// tree.
var spanCounter atomic.Uint64 //nolint:gochecknoglobals // Only for sessions without a tree.

// NextSpanID returns a new span ID that is unique in the session tree of s.
// The IDs count from 1 for each top-level test, so the span header of a
// request has the same bytes on each run.
func NextSpanID[C any](s *Session[C]) string {
	if s.tree == nil {
		return strconv.FormatUint(spanCounter.Add(1), 10)
	}
	return strconv.FormatUint(s.tree.nextSpan.Add(1), 10)
}
