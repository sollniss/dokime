// These tests check that more than 1 goroutine can use the fixture options at
// the same time. The tests find errors only with -race.

package dokime_test

import (
	"context"
	"net/http"
	"sync"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/fixture"
	"github.com/sollniss/dokime/httpenv"
)

// safeStore is a store with a mutex in its fixture factories. Thus a data race
// that the race detector reports comes from dokime, not from this store.
type safeStore struct {
	mu sync.Mutex
	n  int
}

func (s *safeStore) next() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.n++
	return s.n
}

type raceUser struct {
	ID    int
	Name  string
	Admin bool
}

type racePost struct {
	ID       int
	AuthorID int
	Title    string
}

// raceAuthor and sharedSet are package-level values that all workers share.
//
//nolint:gochecknoglobals // The test checks that a shared option is safe.
var (
	raceAuthor = fixture.NewLink(func(p *racePost, u raceUser) { p.AuthorID = u.ID }, fixture.Required())
	sharedSet  = fixture.Set(func(u *raceUser) { u.Admin = true })
)

func newRaceEnv(t *testing.T) *httpenv.Environment {
	t.Helper()
	st := &safeStore{}
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
		dokime.WithStore(st,
			dokime.WithFixture(func(_ context.Context, s *safeStore, mod func(*raceUser)) (raceUser, error) {
				u := raceUser{ID: s.next()}
				mod(&u)
				return u, nil
			}),
			dokime.WithFixture(func(_ context.Context, s *safeStore, mod func(*racePost)) (racePost, error) {
				p := racePost{ID: s.next()}
				mod(&p)
				return p, nil
			}),
		),
		dokime.WithLinks(raceAuthor),
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestSet_IsSafeToShareAcrossWorkers(t *testing.T) {
	newRaceEnv(t).Run(t, func(s *httpenv.Session) {
		got := s.Concurrent(16, func(_ dokime.TestingT, s *httpenv.Session, i int) bool {
			if i%2 == 0 {
				return s.Fixture[raceUser](sharedSet).Admin
			}
			// Change a copy of the shared value while other workers use the
			// value.
			return s.Fixture[racePost](sharedSet.OnAny()).ID != 0
		})
		for i, ok := range got {
			if !ok {
				t.Fatalf("worker %d failed", i)
			}
		}
	})
}

func TestForwarded_IsSafeToShareAcrossWorkers(t *testing.T) {
	newRaceEnv(t).Run(t, func(s *httpenv.Session) {
		fwd := dokime.Forwarded(s, []fixture.Option{
			fixture.Set(func(u *raceUser) { u.Name = "alice" }),
			fixture.Set(func(p *racePost) { p.Title = "t" }),
		})

		got := s.Concurrent(16, func(_ dokime.TestingT, s *httpenv.Session, i int) bool {
			if i%2 == 0 {
				return s.Fixture[raceUser](fwd).Name == "alice"
			}
			return s.Fixture[racePost](fwd).Title == "t"
		})
		for i, ok := range got {
			if !ok {
				t.Fatalf("worker %d failed", i)
			}
		}
	})
}
