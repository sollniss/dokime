// This file contains the rules of a fake mail upstream.

package mailenv

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/ext"
)

// enhancedTemporary is the enhanced code of a temporary failure.
const enhancedTemporary = "4.3.0"

// HandleFunc answers 1 stage of a delivery for [Rule.Handle]. A Reply with
// the code 0 gives the delivery to the older rules. Every other code must be
// between 200 and 599. For another code, the test fails. The delivery then
// gets the reply 451 4.3.0.
type HandleFunc func(t *testing.T, ctx context.Context, d *Delivery) Reply

// Rule is a rule of a fake mail upstream: the reply for the deliveries that the
// matchers of the rule select. Each method that sets the reply replaces the
// reply that the rule had before.
//
// A rule whose matchers read only the recipient applies to each recipient,
// before the content arrives. Every other rule applies to the complete
// message.
type Rule struct {
	matcher Matcher
	stage   Stage
	// owner is the ID of the session that added the rule. The rule applies
	// only to the deliveries of that session and its sub-sessions.
	owner string

	mu     sync.Mutex
	reply  Reply
	handle HandleFunc
	limit  int
	used   int
}

// Fail rejects each delivery that the rule selects with a permanent failure,
// the reply 550. A mail client does not send such a message again.
func (r *Rule) Fail() *Rule {
	return r.setReply(Reply{Code: 550, Enhanced: "5.7.1", Text: "rejected by a rule of the test"})
}

// FailTemporarily rejects each delivery that the rule selects with a
// temporary failure, the reply 451. A mail client can send such a message
// again later. Use it with [Rule.Times] to test a retry.
func (r *Rule) FailTemporarily() *Rule {
	return r.setReply(Reply{Code: 451, Enhanced: enhancedTemporary, Text: "rejected for now by a rule of the test"})
}

// Accept accepts each delivery that the rule selects, at the stage of the
// rule. The older rules of that stage do not apply to them. The rules of the
// other stages still apply.
func (r *Rule) Accept() *Rule {
	return r.setReply(Reply{Code: 250, Enhanced: okEnhanced(r.stage), Text: "OK"})
}

// Handle answers each delivery that the rule selects with the result of fn,
// for a test that needs a specific SMTP reply. Before the content arrives,
// the delivery has an empty message. If fn is nil, Handle panics.
func (r *Rule) Handle(fn HandleFunc) *Rule {
	if fn == nil {
		panic("mailenv: rule: Handle: fn must not be nil")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reply, r.handle = Reply{}, fn
	return r
}

// Times limits the rule to the next n deliveries that the rule answers. Later
// deliveries go to the older rules. If n is less than 1, Times panics.
func (r *Rule) Times(n int) *Rule {
	if n <= 0 {
		panic(fmt.Sprintf("mailenv: rule: Times: n must be positive, got %d", n))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.limit = n
	return r
}

func (r *Rule) setReply(reply Reply) *Rule {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reply, r.handle = reply, nil
	return r
}

// claim counts 1 use of the rule. If [Rule.Times] allows no more uses, claim
// reports false.
func (r *Rule) claim() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.limit > 0 && r.used >= r.limit {
		return false
	}
	r.used++
	return true
}

// release gives back 1 use of the rule, for a delivery that the rule gave to
// the older rules.
func (r *Rule) release() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.used--
}

// answer returns the reply of the rule. A reply with the code 0 means that the
// older rules decide.
func (r *Rule) answer(ctx context.Context, t *testing.T, d *Delivery) Reply {
	r.mu.Lock()
	reply, handle := r.reply, r.handle
	r.mu.Unlock()
	switch {
	case handle != nil:
		reply = handle(t, ctx, d)
		if reply.Code != 0 && !validReplyCode(reply.Code) {
			t.Errorf("mailenv: the rule %s: Handle: the reply code must be 0 or between 200 and 599, got %d",
				r.matcher.String(), reply.Code)
			return Reply{
				Code:     451,
				Enhanced: enhancedTemporary,
				Text:     "mailenv: the rule " + r.matcher.String() + " has a reply code that is not valid",
			}
		}
		return reply
	case reply.Code != 0:
		return reply
	default:
		return Reply{
			Code:     451,
			Enhanced: enhancedTemporary,
			Text:     "mailenv: the rule " + r.matcher.String() + " has no reply",
		}
	}
}

// validReplyCode reports whether code is the code of a final SMTP reply.
func validReplyCode(code int) bool { return code >= 200 && code <= 599 }

// stageOf returns the stage at which a rule with the matcher applies.
func stageOf(m Matcher) Stage {
	if f := m.reads(); f == 0 || f&readsMessage != 0 {
		return StageData
	}
	return StageRcpt
}

// ruleList holds the rules of 1 upstream in 1 session tree. A change never
// writes into the underlying array of the old slice, so the snapshot method
// returns the slice without a copy.
type ruleList struct {
	mu    sync.Mutex
	rules []*Rule
}

func (l *ruleList) add(r *Rule) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rules = append(slices.Clip(l.rules), r)
}

func (l *ruleList) remove(r *Rule) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rules = slices.DeleteFunc(slices.Clone(l.rules), func(x *Rule) bool { return x == r })
}

func (l *ruleList) snapshot() []*Rule {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.rules
}

// decide applies the rules of the stage to d from the newest rule to the oldest
// rule and returns the first reply with a code. Without such a rule, decide
// returns the reply that accepts the stage.
func (l *ruleList) decide(ctx context.Context, root *dokime.Core, stage Stage, d *Delivery) Reply {
	session := ext.RequestSession(ctx, root)
	for _, rule := range slices.Backward(l.snapshot()) {
		if rule.stage != stage || !ext.Within(session, rule.owner) {
			continue
		}
		if !rule.matcher.match(d) || !rule.claim() {
			continue
		}
		if reply := rule.answer(ctx, dokime.CoreOf(session).T(), d); reply.Code != 0 {
			return reply
		}
		rule.release()
	}
	return Reply{Code: 250, Enhanced: okEnhanced(stage), Text: "OK"}
}

// okEnhanced returns the enhanced code of the reply that accepts the stage.
func okEnhanced(stage Stage) string {
	switch stage {
	case StageMail:
		return "2.1.0"
	case StageRcpt:
		return "2.1.5"
	case StageData:
		return enhancedOK
	default:
		return enhancedOK
	}
}
