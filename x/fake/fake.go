package fake

import (
	"testing"

	"github.com/brianvoe/gofakeit/v7"

	"github.com/sollniss/dokime"
)

// FakeMixin adds a [*gofakeit.Faker] to a session or to your own struct that
// embeds an App. Embed FakeMixin as a value. The zero value is ready to use,
// because [dokime.NewCustomEnvironment] seeds it for every session, every
// sub-session, and every [dokime.SessionBase.Concurrent] worker.
type FakeMixin struct { //nolint:revive // The name matches the other mixins. Users embed it by this name.
	// Fake is a gofakeit.Faker that the environment seeds from the
	// deterministic random generator of the session.
	Fake *gofakeit.Faker
}

// NewFakeMixin creates a [FakeMixin] and seeds it from the random generator of
// the session. Use NewFakeMixin for a FakeMixin outside a session that
// [dokime.NewCustomEnvironment] creates.
func NewFakeMixin(s dokime.Session) FakeMixin {
	c := dokime.CoreOf(s)
	var m FakeMixin
	m.Bind(c.T(), c.FactoryContext())
	return m
}

// New returns a [*gofakeit.Faker] for the test t, for code that has no
// session. It reads from [dokime.RandFor], so the same test gets the same data
// on each run. The results of 2 calls of New in 1 test do not give the same
// data. The data is not the data of [FakeMixin.Fake] in a session of t.
func New(t testing.TB) *gofakeit.Faker {
	// The lock argument is false, because the Rand already has a mutex.
	return gofakeit.NewFaker(dokime.RandFor(t), false)
}

// Bind implements [dokime.Binder]. It seeds Fake from the session, so every
// sub-session and every worker reads from its own random generator.
func (m *FakeMixin) Bind(_ *testing.T, c *dokime.FactoryContext) {
	// The lock argument is false, because the Rand of the session already has
	// a mutex.
	m.Fake = gofakeit.NewFaker(c.Rand(), false)
}
