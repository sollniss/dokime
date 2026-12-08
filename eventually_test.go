package dokime_test

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
)

func TestEventually_ReturnsOnceConditionHolds(t *testing.T) {
	for _, tc := range []struct {
		name   string
		holdAt int
		poll   func(s *httpenv.Session, cond func() bool)
	}{
		{"immediately", 1, func(s *httpenv.Session, cond func() bool) { s.Eventually(cond) }},
		{"after several polls", 3, func(s *httpenv.Session, cond func() bool) {
			s.Eventually(cond, dokime.Interval(10*time.Millisecond))
		}},
		{"EventuallyWith", 2, func(s *httpenv.Session, cond func() bool) {
			s.EventuallyWith(
				func() (bool, string) { return cond(), "still warming up" },
				dokime.Interval(time.Millisecond),
			)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls int
			httpenv.Run(t, nil, func(s *httpenv.Session) {
				tc.poll(s, func() bool {
					calls++
					return calls >= tc.holdAt
				})
			})
			if calls != tc.holdAt {
				t.Errorf("the condition ran %d times, want %d", calls, tc.holdAt)
			}
		})
	}
}

func TestEventually_TimeoutFailsTest(t *testing.T) {
	opts := []dokime.EventuallyOption{
		dokime.Timeout(50 * time.Millisecond),
		dokime.Interval(10 * time.Millisecond),
	}
	for _, tc := range []struct {
		name string
		run  func(t *testing.T, fn func(s *httpenv.Session))
		poll func(s *httpenv.Session)
		want string
	}{
		{
			name: "plain",
			run:  func(t *testing.T, fn func(s *httpenv.Session)) { httpenv.Run(t, nil, fn) },
			poll: func(s *httpenv.Session) { s.Eventually(func() bool { return false }, opts...) },
			want: "dokime: Eventually: condition not met after 50ms",
		},
		{
			name: "bubble",
			run:  func(t *testing.T, fn func(s *httpenv.Session)) { httpenv.RunInBubble(t, nil, fn) },
			poll: func(s *httpenv.Session) { s.Eventually(func() bool { return false }, opts...) },
			want: "dokime: Eventually: condition not met after 50ms (fake time)",
		},
		{
			name: "EventuallyWith",
			run:  func(t *testing.T, fn func(s *httpenv.Session)) { httpenv.Run(t, nil, fn) },
			poll: func(s *httpenv.Session) {
				s.EventuallyWith(func() (bool, string) { return false, "rows = 0, want 3" }, opts...)
			},
			want: "condition not met after 50ms: rows = 0, want 3",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failed, out := dokimetest.FailedOutput(func(t *testing.T) { tc.run(t, tc.poll) })
			if !failed {
				t.Fatal("expected the timeout to fail the test")
			}
			if !strings.Contains(out, tc.want) {
				t.Errorf("output does not contain %q:\n%s", tc.want, out)
			}
		})
	}
}

func TestEventually_PanicsOnZeroIntervalOrTimeout(t *testing.T) {
	for _, tc := range []struct {
		name string
		opt  dokime.EventuallyOption
		want string
	}{
		{"interval", dokime.Interval(0), "Interval must be > 0"},
		{"timeout", dokime.Timeout(0), "Timeout must be > 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if r, _ := recover().(string); !strings.Contains(r, tc.want) {
					t.Fatalf("expected a panic with %q, got %q", tc.want, r)
				}
			}()
			httpenv.Run(t, nil, func(s *httpenv.Session) {
				s.Eventually(func() bool { return true }, tc.opt)
			})
		})
	}
}

func TestEventually_PollsOnFakeClockInBubble(t *testing.T) {
	httpenv.RunInBubble(t, nil, func(s *httpenv.Session) {
		var ready atomic.Bool
		go func() {
			time.Sleep(200 * time.Millisecond)
			ready.Store(true)
		}()

		start := time.Now()
		s.Eventually(
			ready.Load,
			dokime.Timeout(2*time.Second),
			dokime.Interval(100*time.Millisecond),
		)
		elapsed := time.Since(start)

		// Eventually returns at 200 ms of fake time. Values from 200 ms to 500 ms
		// pass the test.
		if elapsed < 200*time.Millisecond {
			t.Errorf("completed too early: %v", elapsed)
		}
		if elapsed > 500*time.Millisecond {
			t.Errorf("took too long in fake time: %v", elapsed)
		}
	})
}
