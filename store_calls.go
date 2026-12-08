// This file contains the statements that the application sends to a store and
// the patterns that select the statements. The statements go to the same call
// log as the outbound calls, so a [Span] also sees the statements of 1
// request.

package dokime

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"
	"unicode/utf8"

	"github.com/sollniss/dokime/assertion"
	"github.com/sollniss/dokime/internal/engine"
	"github.com/sollniss/dokime/statement"
)

// ContextWithoutStoreCalls returns a copy of ctx with the values and the
// cancellation of ctx. The recorder does not record the statements with this
// context. No [StoreRule] applies to them. Use it for the statements of the
// test itself, so the assertions see only the statements of the application.
func ContextWithoutStoreCalls(ctx context.Context) context.Context {
	return engine.WithUntracked[Core](ctx)
}

// StoreCall is the exchange of a recorded statement. Read it with
// [assertion.Set.At] of a [StoreCallSet] or with [ExchangeOf].
type StoreCall struct {
	// Statement is the statement that the application sent.
	Statement statement.Statement
	// Args are the arguments of the statement.
	Args []any
	// Tx is the ID of the transaction of the application that the statement
	// belongs to. Outside a transaction, Tx is 0. A BEGIN, COMMIT, or
	// ROLLBACK has the ID of its transaction.
	Tx uint64
	// Rows is the number of rows that the statement changed or returned. If
	// the store did not report the number, Rows is -1.
	Rows int64
	// Fault is the fault that a [StoreRule] injected, or "". A rule with
	// [StoreRule.ReturnError] sets Injected but not Fault.
	Fault Fault
	// Injected is true if a [StoreRule] gave the error of the statement.
	Injected bool
}

// DescribeCall renders the statement for failure messages, for example
// "UPDATE accounts SET n = n - 1 [tx 1, rows 1]".
func (c *StoreCall) DescribeCall() string {
	var sb strings.Builder
	sb.WriteString(describeStatement(c.Statement))
	sep := " ["
	note := func(label string) {
		sb.WriteString(sep)
		sb.WriteString(label)
		sep = ", "
	}
	if c.Tx != 0 {
		note("tx ")
		sb.WriteString(strconv.FormatUint(c.Tx, 10))
	}
	if c.Rows >= 0 {
		note("rows ")
		sb.WriteString(strconv.FormatInt(c.Rows, 10))
	}
	if c.Injected {
		note("injected")
	}
	if sep != " [" {
		sb.WriteByte(']')
	}
	return sb.String()
}

// describeStatement renders the text of a statement on 1 line, as
// [strings.Fields] and [strings.Join] do. It reads only up to maxStatementText
// bytes, so a long text takes no more work than a short one.
func describeStatement(st statement.Statement) string {
	if isOneLine(st.Text) {
		return st.Text
	}
	if v, ok := describedTexts.m.Load(st.Text); ok {
		return v.(string) //nolint:errcheck,forcetypeassert // The cache holds only string values.
	}
	out := describeText(st.Text)
	if out == "" {
		// The text has only spaces.
		return st.Verb
	}
	if len(st.Text) <= maxDescribedText && describedTexts.count.Load() < maxDescribedTexts {
		if _, loaded := describedTexts.m.LoadOrStore(st.Text, out); !loaded {
			describedTexts.count.Add(1)
		}
	}
	return out
}

const maxStatementText = 100

// describeText is [describeStatement] without the cache. For a text with only
// spaces, it returns "".
func describeText(text string) string {
	var sb strings.Builder
	sb.Grow(min(len(text), maxStatementText+1))
	pendingSpace := false
	for i := 0; i < len(text) && sb.Len() <= maxStatementText; {
		r, size := utf8.DecodeRuneInString(text[i:])
		if unicode.IsSpace(r) {
			pendingSpace = sb.Len() > 0
		} else {
			if pendingSpace {
				sb.WriteByte(' ')
				pendingSpace = false
			}
			// Write the bytes of the text, so an invalid byte stays as it is.
			sb.WriteString(text[i : i+size])
		}
		i += size
	}
	out := sb.String()
	if len(out) > maxStatementText {
		return out[:maxStatementText] + "..."
	}
	return out
}

// isOneLine reports whether describeText returns the text itself.
func isOneLine(text string) bool {
	if text == "" || len(text) > maxStatementText || text[0] == ' ' || text[len(text)-1] == ' ' {
		return false
	}
	for i := range len(text) {
		switch c := text[i]; {
		case c >= utf8.RuneSelf, c == '\t', c == '\n', c == '\v', c == '\f', c == '\r':
			return false
		case c == ' ' && text[i-1] == ' ':
			return false
		}
	}
	return true
}

// describedTexts is the cache of [describeStatement], with the limits of the
// cache of [statement.SQLDialect.Classify].
//
//nolint:gochecknoglobals // 1 cache for the process.
var describedTexts struct {
	m     sync.Map // text string -> rendered string
	count atomic.Int64
}

const (
	maxDescribedTexts = 4096
	maxDescribedText  = 4096
)

// StoreCallSet is the set of statements of 1 store that match a pattern.
// [StoreHandle.Calls] and [StoreHandle.SpanCalls] return it.
//
// A pattern has the form "OP" or "OP TARGET":
//
//   - The first part is a verb of the store, for example SELECT or UPDATE,
//     or a kind. The kinds are "read", "write", "tx", "ddl", and "other", in
//     lower case. A verb can be in any case. "*" matches all statements.
//   - The second part is a table or a key. It can have * for any text.
//     Without the second part, the pattern matches all targets.
//
// These patterns are examples:
//
//   - "UPDATE accounts"
//   - "write *"
//   - "read orders"
//   - "COMMIT"
//   - "* session:*"
//
// StoreCallSet is the statement view of a [CallSet]. The [assertion.Chain] of
// the set controls its assertions: after an assertion fails, later assertions
// on the same set do nothing.
type StoreCallSet struct {
	assertion.Set[*StoreCallSet, *StoreCall]

	set *CallSet
}

func newStoreCallSet(set *CallSet) *StoreCallSet {
	c := &StoreCallSet{set: set}
	c.Set = ViewSet(set, c,
		func(_ int, call *Call) *StoreCall { return MustExchangeOf[*StoreCall](call) },
		func() *StoreCall { return &StoreCall{} })
	return c
}

// Calls returns the [CallSet] below this view.
func (c *StoreCallSet) Calls() *CallSet { return c.set }

// SameTx fails the test if the statements that matched are not all in the
// same transaction of the application. A statement outside a transaction
// also fails the test. An empty set passes.
func (c *StoreCallSet) SameTx() *StoreCallSet {
	c.set.s.t.Helper()
	if c.set.chain.Failed() || c.set.Len() == 0 {
		return c
	}
	first := MustExchangeOf[*StoreCall](c.set.calls[0]).Tx
	for _, call := range c.set.calls {
		if tx := MustExchangeOf[*StoreCall](call).Tx; tx == 0 || tx != first {
			c.set.chain.Derive("SameTx()").Failf(
				"assert", "expected all matching statements in 1 transaction%s", c.set.summary(),
			)
			break
		}
	}
	return c
}

// storeMatcher selects the statements of 1 store with a pattern.
type storeMatcher struct {
	// store names the store in error messages. The field key is the store of
	// the statements that the matcher selects.
	store   string
	key     storeKey
	pattern string
	// verb is the verb of the pattern in upper case, or "".
	verb string
	kind statement.Kind
	// target is the target pattern, or "" for all targets.
	target string
}

// parseStorePattern parses a pattern of the form "OP" or "OP TARGET".
func parseStorePattern(key storeKey, pattern string) (*storeMatcher, error) {
	store := storeLabel(key)
	fields := strings.Fields(pattern)
	if len(fields) == 0 || len(fields) > 2 {
		return nil, fmt.Errorf(
			"dokime: store %s: invalid pattern %q: want \"OP\" or \"OP TARGET\", "+
				"e.g. \"UPDATE accounts\", \"write *\", or \"COMMIT\"",
			store, pattern,
		)
	}
	m := &storeMatcher{store: store, key: key, pattern: pattern}
	switch op := fields[0]; statement.Kind(op) {
	case statement.Read, statement.Write, statement.Tx, statement.DDL, statement.Other:
		m.kind = statement.Kind(op)
	default:
		if op != "*" {
			m.verb = strings.ToUpper(op)
		}
	}
	if len(fields) == 2 && fields[1] != "*" {
		m.target = fields[1]
	}
	return m, nil
}

func (m *storeMatcher) MatchCall(c *Call) bool {
	sc, ok := c.Exchange.(*StoreCall)
	if !ok || c.store != m.key {
		return false
	}
	return m.matchStatement(&sc.Statement)
}

func (m *storeMatcher) String() string { return m.pattern }

// storeScope limits a matcher of the test to the statements of 1 store.
type storeScope struct {
	key storeKey
	m   CallMatcher
}

func (s storeScope) MatchCall(c *Call) bool {
	_, ok := c.Exchange.(*StoreCall)
	return ok && c.store == s.key && s.m.MatchCall(c)
}

func (s storeScope) String() string { return s.m.String() }

func (m *storeMatcher) matchStatement(st *statement.Statement) bool {
	if m.verb != "" && m.verb != st.Verb {
		return false
	}
	if m.kind != "" && m.kind != st.Kind {
		return false
	}
	if m.target == "" {
		return true
	}
	for _, t := range st.Targets {
		if matchTarget(m.target, t) {
			return true
		}
	}
	return false
}

// matchTarget reports whether a target matches a pattern. The pattern can
// have * for any text. The case of letters does not matter. A pattern without
// a dot also matches the last part of a name with a schema, so "users"
// matches "public.users".
func matchTarget(pattern, target string) bool {
	if globFold(pattern, target) {
		return true
	}
	if !strings.Contains(pattern, ".") {
		if _, last, ok := strings.CutLast(target, "."); ok {
			return globFold(pattern, last)
		}
	}
	return false
}

// globFold matches s against a pattern in which * is any text. The case of
// letters does not matter.
func globFold(pattern, s string) bool {
	parts := strings.Split(strings.ToLower(pattern), "*")
	s = strings.ToLower(s)
	if len(parts) == 1 {
		return s == parts[0]
	}
	if !strings.HasPrefix(s, parts[0]) {
		return false
	}
	s = s[len(parts[0]):]
	last := parts[len(parts)-1]
	for _, p := range parts[1 : len(parts)-1] {
		i := strings.Index(s, p)
		if i < 0 {
			return false
		}
		s = s[i+len(p):]
	}
	return strings.HasSuffix(s, last)
}
