// All tests in this file share the entities and the links below. The links
// have the forms that the tables of a real database have:
//
//   - A chain of parent entities.
//   - 2 links from 1 child type to 1 parent type.
//   - 2 paths from 1 child type to the same parent type.
//   - An optional link from a type to the same type.
//   - A cycle.

package dokime_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/fixture"
	"github.com/sollniss/dokime/httpenv"
)

type fixtureUser struct {
	ID    int
	Name  string
	Admin bool
}

type fixturePost struct {
	ID       int
	AuthorID int
	Title    string
}

type fixtureComment struct {
	ID       int
	PostID   int
	AuthorID int // A second user. It is not the author of the post.
	Body     string
}

type fixtureAccount struct {
	ID      int
	Balance int
}

type fixtureTransfer struct {
	ID     int
	FromID int
	ToID   int
}

type fixtureCustomer struct {
	ID   int
	Name string
}

type fixtureAddress struct {
	ID         int
	CustomerID int
	City       string
}

type fixtureOrder struct {
	ID         int
	CustomerID int
	AddressID  int
}

// fixtureCategory has an optional parent entity of the same type.
type fixtureCategory struct {
	ID       int
	ParentID int
	Name     string
}

// fixtureCompany and fixtureEmployee have links to each other. No order of the
// INSERT statements can set the 2 foreign keys.
type fixtureCompany struct {
	ID      int
	Name    string
	OwnerID int
}

type fixtureEmployee struct {
	ID        int
	Name      string
	CompanyID int
}

// fixtureBlog is a composite type of 2 or more entities.
type fixtureBlog struct {
	Author fixtureUser
	Posts  []fixturePost
}

// The links are values, not options in each call, so Go checks the types of
// each call at compile time. Also, no test contains a role string.

//nolint:gochecknoglobals // All tests below share these links. No test changes them.
var (
	postAuthor    = fixture.NewLink(func(p *fixturePost, u fixtureUser) { p.AuthorID = u.ID }, fixture.Required())
	commentPost   = fixture.NewLink(func(c *fixtureComment, p fixturePost) { c.PostID = p.ID }, fixture.Required())
	commentAuthor = fixture.NewLink(func(c *fixtureComment, u fixtureUser) { c.AuthorID = u.ID },
		fixture.Required(), fixture.Role("commenter"))

	// transferFrom and transferTo are 2 links from 1 child type to 1 parent
	// type.
	transferFrom = fixture.NewLink(func(tr *fixtureTransfer, a fixtureAccount) { tr.FromID = a.ID },
		fixture.Required(), fixture.Role("from"))
	transferTo = fixture.NewLink(func(tr *fixtureTransfer, a fixtureAccount) { tr.ToID = a.ID },
		fixture.Required(), fixture.Role("to"))

	// addressCustomer and orderCustomer are on 2 paths to fixtureCustomer with
	// the default role, so the 2 paths share 1 fixtureCustomer.
	addressCustomer = fixture.NewLink(
		func(a *fixtureAddress, c fixtureCustomer) { a.CustomerID = c.ID },
		fixture.Required(),
	)
	orderCustomer = fixture.NewLink(
		func(o *fixtureOrder, c fixtureCustomer) { o.CustomerID = c.ID },
		fixture.Required(),
	)
	orderAddress = fixture.NewLink(func(o *fixtureOrder, a fixtureAddress) { o.AddressID = a.ID }, fixture.Required())

	// categoryParent is an optional link to the same type.
	categoryParent = fixture.NewLink(func(c *fixtureCategory, p fixtureCategory) { c.ParentID = p.ID })

	// employeeCompany and companyOwner are a cycle. The deferred link
	// companyOwner opens the cycle.
	employeeCompany = fixture.NewLink(
		func(e *fixtureEmployee, c fixtureCompany) { e.CompanyID = c.ID },
		fixture.Required(),
	)
	companyOwner = fixture.NewLink(func(c *fixtureCompany, e fixtureEmployee) { c.OwnerID = e.ID },
		fixture.Required(), fixture.Role("owner"), fixture.Deferred())
)

func newFixtureEnv(t *testing.T) *httpenv.Environment {
	t.Helper()

	// The fixture functions can run on multiple workers at the same time, so
	// the ID counter is atomic and a mutex guards the map.
	var seq atomic.Int64
	id := func() int { return int(seq.Add(1)) }

	var updatedMu sync.Mutex
	updated := map[int]int{}

	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
		dokime.WithStore(
			newMapStore(),
			fixtureOf(func(v *fixtureUser) { v.ID, v.Name = id(), "default-user" }),
			fixtureOf(func(v *fixturePost) { v.ID, v.Title = id(), "default-post" }),
			fixtureOf(func(v *fixtureComment) { v.ID, v.Body = id(), "default-comment" }),
			fixtureOf(func(v *fixtureAccount) { v.ID, v.Balance = id(), 100 }),
			fixtureOf(func(v *fixtureTransfer) { v.ID = id() }),
			fixtureOf(func(v *fixtureCustomer) { v.ID, v.Name = id(), "default-customer" }),
			fixtureOf(func(v *fixtureAddress) { v.ID, v.City = id(), "Tokyo" }),
			fixtureOf(func(v *fixtureOrder) { v.ID = id() }),
			fixtureOf(func(v *fixtureCategory) { v.ID, v.Name = id(), "default-category" }),
			fixtureOf(func(v *fixtureCompany) { v.ID, v.Name = id(), "default-company" }),
			fixtureOf(func(v *fixtureEmployee) { v.ID, v.Name = id(), "default-employee" }),
			dokime.WithUpdate(func(_ context.Context, _ *mapStore, c *fixtureCompany) error {
				updatedMu.Lock()
				updated[c.ID] = c.OwnerID
				updatedMu.Unlock()
				return nil
			}),
		),

		dokime.WithLinks(
			postAuthor, commentPost, commentAuthor,
			transferFrom, transferTo,
			addressCustomer, orderCustomer, orderAddress,
			categoryParent,
			employeeCompany, companyOwner,
		),
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

// fixtureOf creates a WithFixture option from a function that sets the default
// values.
func fixtureOf[T any](defaults func(*T), opts ...dokime.RegisteredFixtureOption) dokime.StoreOption {
	return dokime.WithFixture(func(_ context.Context, _ *mapStore, mod func(*T)) (T, error) {
		var v T
		defaults(&v)
		mod(&v)
		return v, nil
	}, opts...)
}

func TestRole_SeparatesLinksToSameType(t *testing.T) {
	// Only the role is different between the 2 links.
	newFixtureEnv(t).Run(t, func(s *httpenv.Session) {
		tr := s.Fixture[fixtureTransfer](
			fixture.Set(func(a *fixtureAccount) { a.Balance = 500 }).On(transferFrom),
			fixture.Set(func(a *fixtureAccount) { a.Balance = 0 }).On(transferTo),
		)

		if tr.FromID == 0 || tr.ToID == 0 || tr.FromID == tr.ToID {
			t.Fatalf("want two distinct accounts: %+v", tr)
		}
	})
}

func TestDeferred_ClosesCycle(t *testing.T) {
	newFixtureEnv(t).Run(t, func(s *httpenv.Session) {
		var owner fixtureEmployee
		c := s.Fixture[fixtureCompany](fixture.Into(&owner).On(companyOwner))

		if c.OwnerID != owner.ID {
			t.Fatalf("company owner not wired after the fact: %+v %+v", c, owner)
		}
		if owner.CompanyID != c.ID {
			t.Fatalf("employee not wired to the company: %+v %+v", owner, c)
		}
	})
}

func TestFixtureN_SiblingsShareParents(t *testing.T) {
	// "3 comments on a post" means that the 3 comments share 1 post.
	for _, tc := range []struct {
		name   string
		create func(s *httpenv.Session) (ids, parents []int)
	}{
		{"required parent", func(s *httpenv.Session) (ids, parents []int) {
			for _, c := range s.FixtureN[fixtureComment](3) {
				ids, parents = append(ids, c.ID), append(parents, c.PostID)
			}
			return ids, parents
		}},
		{"deferred parent", func(s *httpenv.Session) (ids, parents []int) {
			for _, c := range s.FixtureN[fixtureCompany](3) {
				ids, parents = append(ids, c.ID), append(parents, c.OwnerID)
			}
			return ids, parents
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			newFixtureEnv(t).Run(t, func(s *httpenv.Session) {
				ids, parents := tc.create(s)
				if len(ids) != 3 || ids[0] == ids[1] || ids[1] == ids[2] {
					t.Fatalf("want 3 distinct siblings, got IDs %v", ids)
				}
				for _, p := range parents {
					if p == 0 || p != parents[0] {
						t.Fatalf("siblings should share one parent, got parent IDs %v", parents)
					}
				}
			})
		})
	}
}

func TestFor_LeavesParentsUncreated(t *testing.T) {
	newFixtureEnv(t).Run(t, func(s *httpenv.Session) {
		post := s.Fixture[fixturePost]() // This call also creates a fixtureUser.
		var (
			commenter fixtureUser
			closure   fixture.Closure
		)
		c := s.Fixture[fixtureComment](fixture.For(post), fixture.Into(&commenter).On(commentAuthor),
			fixture.Record(&closure))

		if c.PostID != post.ID {
			t.Fatalf("not attached to the pinned post: %+v", c)
		}
		if commenter.ID == post.AuthorID {
			t.Fatalf("commenter should still be its own user: %+v", commenter)
		}
		// The call creates no post and no author of the post.
		if closure.Len() != 2 {
			t.Fatalf("want 2 created entities, got %d: %+v", closure.Len(), maps.Collect(closure.All()))
		}
	})
}

func distinctParents(cats []fixtureCategory) int {
	seen := map[int]bool{}
	for _, c := range cats {
		if c.ParentID != 0 {
			seen[c.ParentID] = true
		}
	}
	return len(seen)
}

func TestNewEnvironment_RejectsUnworkableModel(t *testing.T) {
	// httpenv.New returns the error. The error does not come later, in the
	// first test that uses the type.
	base := func(extra ...dokime.EnvironmentOption) error {
		opts := []dokime.EnvironmentOption{
			dokime.WithStore(newMapStore(),
				fixtureOf(func(v *fixtureUser) { v.ID = 1 }),
				fixtureOf(func(v *fixturePost) { v.ID = 2 }),
				fixtureOf(func(v *fixtureCompany) { v.ID = 3 }),
			),
		}
		opts = append(opts, extra...)
		_, err := httpenv.New(
			func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() }, opts...)
		return err
	}

	for _, tc := range []struct {
		name string
		opts []dokime.EnvironmentOption
		want []string
	}{
		{
			name: "required parent has no factory",
			opts: []dokime.EnvironmentOption{
				dokime.WithLink(func(p *fixturePost, c fixtureCustomer) { p.AuthorID = c.ID }, fixture.Required()),
			},
			want: []string{"is Required but", "has no fixture factory", "dokime.WithFixture"},
		},
		{
			name: "deferred child has no update function",
			opts: []dokime.EnvironmentOption{
				dokime.WithLink(func(c *fixtureCompany, u fixtureUser) { c.OwnerID = u.ID }, fixture.Deferred()),
			},
			want: []string{"is Deferred but", "no update function", "dokime.WithUpdate"},
		},
		{
			// The message must not ask for Deferred, because with Deferred, each
			// row is its own parent entity.
			name: "self-required link",
			opts: []dokime.EnvironmentOption{
				dokime.WithLink(func(p *fixturePost, q fixturePost) { p.AuthorID = q.ID }, fixture.Required()),
			},
			want: []string{"Required parent of itself", "Drop Required", "fixture.For"},
		},
		{
			name: "cycle of required links",
			opts: []dokime.EnvironmentOption{dokime.WithLinks(
				fixture.NewLink(func(p *fixturePost, u fixtureUser) { p.AuthorID = u.ID }, fixture.Required()),
				fixture.NewLink(func(u *fixtureUser, p fixturePost) { u.ID = p.ID }, fixture.Required()),
			)},
			want: []string{"cycle of Required links", "fixturePost -> dokime_test.fixtureUser", "fixture.Deferred()"},
		},
		{
			name: "duplicate WithLink",
			opts: []dokime.EnvironmentOption{
				dokime.WithLink(func(p *fixturePost, u fixtureUser) { p.AuthorID = u.ID }),
				dokime.WithLink(func(p *fixturePost, u fixtureUser) { p.AuthorID = u.ID }),
			},
			want: []string{"duplicate link registration"},
		},
		{
			name: "duplicate link in WithLinks",
			opts: []dokime.EnvironmentOption{dokime.WithLinks(postAuthor, postAuthor)},
			want: []string{"duplicate link registration"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := base(tc.opts...)
			if err == nil {
				t.Fatal("expected httpenv.New to reject this model")
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("error missing %q:\n%s", want, err)
				}
			}
		})
	}
}

func TestFixture_ReportsOptionThatMatchesNothing(t *testing.T) {
	// Such an option is an error in the test code, so it fails the test.
	for _, tc := range []struct {
		name string
		fn   func(s *httpenv.Session)
		want []string
	}{
		{
			// The test provides a child entity, not a parent entity.
			name: "inverted direction",
			fn: func(s *httpenv.Session) {
				comment := s.Fixture[fixtureComment]()
				s.Fixture[fixturePost](fixture.For(comment))
			},
			want: []string{"fixture.For targets dokime_test.fixtureComment", "links TO one of them", "Did you mean s.Fixture["},
		},
		{
			name: "wrong role",
			fn: func(s *httpenv.Session) {
				s.Fixture[fixtureComment](fixture.Set(func(u *fixtureUser) { u.Admin = true }).OnRole("author"))
			},
			want: []string{`under role "author"`, `was created, but under role`, `"commenter"`, ".On(edge)"},
		},
		{
			// The call always creates an entity of the root type, so the
			// message must not name roles.
			name: "pin of the root type",
			fn: func(s *httpenv.Session) {
				post := s.Fixture[fixturePost]()
				s.Fixture[fixturePost](fixture.For(post))
			},
			want: []string{"fixture.For targets dokime_test.fixturePost", "is the type this call creates", "cannot be supplied"},
		},
		{
			name: "unrelated type",
			fn: func(s *httpenv.Session) {
				s.Fixture[fixturePost](fixture.Set(func(a *fixtureAccount) { a.Balance = 1 }))
			},
			want: []string{
				"never applied", "fixture.Set targets dokime_test.fixtureAccount",
				"this call created:", "none of them is reachable",
			},
		},
		{
			name: "In of a store without the type",
			fn: func(s *httpenv.Session) {
				s.Fixture[fixturePost](fixture.In[*mapStore]("nonexistent"))
			},
			want: []string{"was never applied"},
		},
		{
			// The failure names the member, not the Preset value.
			name: "member of a Preset",
			fn: func(s *httpenv.Session) {
				s.Fixture[fixturePost](fixture.Preset(
					fixture.Set(func(u *fixtureUser) { u.Name = "alice" }),
					fixture.Set(func(a *fixtureAccount) { a.Balance = 1 }),
				))
			},
			want: []string{"fixture.Set targets dokime_test.fixtureAccount"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failed, out := dokimetest.FailedOutput(func(t *testing.T) {
				newFixtureEnv(t).Run(t, tc.fn)
			})
			if !failed {
				t.Fatal("expected the call to fail the test")
			}
			for _, want := range tc.want {
				if !strings.Contains(out, want) {
					t.Fatalf("diagnostic missing %q:\n%s", want, out)
				}
			}
		})
	}
}

func TestVia_SetsParentOfNamedLink(t *testing.T) {
	// Go checks the types of Via and On at compile time, so these calls must
	// not compile:
	//
	//	fixture.Via(commentAuthor, somePost)   // somePost is not a fixtureUser
	//	fixture.Via(transferFrom, someUser)    // someUser is not a fixtureAccount
	//	fixture.Set(func(a *fixtureAccount) {}).On(commentAuthor) // edge's parent is fixtureUser, not fixtureAccount
	//	fixture.Into(&someUser).On(transferFrom)              // edge's parent is fixtureAccount, not fixtureUser
	newFixtureEnv(t).Run(t, func(s *httpenv.Session) {
		alice := s.Fixture[fixtureUser]()
		c := s.Fixture[fixtureComment](fixture.Via(commentAuthor, alice))

		if c.AuthorID != alice.ID {
			t.Fatalf("Via did not pin the commenter: %+v", c)
		}
	})
}

// newTwoStoreEnv registers 2 stores with a fixture for fixtureUser.
func newTwoStoreEnv(t *testing.T, opts ...dokime.RegisteredFixtureOption) *httpenv.Environment {
	t.Helper()
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
		dokime.WithStore(newMapStore(),
			fixtureOf(func(v *fixtureUser) { v.ID, v.Name = 1, "from-primary" }, opts...),
		),
		dokime.WithStore(newMapStore(),
			dokime.WithName("secondary"),
			fixtureOf(func(v *fixtureUser) { v.ID, v.Name = 2, "from-secondary" }),
		),
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestInto_CapturesEntityOfEachRole(t *testing.T) {
	newFixtureEnv(t).Run(t, func(s *httpenv.Session) {
		var author, commenter fixtureUser
		s.Fixture[fixtureComment](
			fixture.Into(&author).On(postAuthor),
			fixture.Into(&commenter).On(commentAuthor),
		)
		if author.ID == 0 || commenter.ID == 0 || author.ID == commenter.ID {
			t.Fatalf("both users should be reachable and distinct: %+v %+v", author, commenter)
		}
	})
}

func TestFixture_AmbiguousOptionIsReported(t *testing.T) {
	// dokime must report the option and not select 1 of the links.
	for _, tc := range []struct {
		name string
		fn   func(s *httpenv.Session)
	}{
		{"Into", func(s *httpenv.Session) {
			var u fixtureUser
			s.Fixture[fixtureComment](fixture.Into(&u))
		}},
		{"For", func(s *httpenv.Session) {
			alice := s.Fixture[fixtureUser]()
			s.Fixture[fixtureComment](fixture.For(alice))
		}},
		{"Set", func(s *httpenv.Session) {
			s.Fixture[fixtureComment](fixture.Set(func(u *fixtureUser) { u.Admin = true }))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, out := dokimetest.FailedOutput(func(t *testing.T) {
				newFixtureEnv(t).Run(t, tc.fn)
			})
			for _, want := range []string{
				"ambiguous options", "2 different links",
				`"commenter"`, ".OnAny()",
			} {
				if !strings.Contains(out, want) {
					t.Fatalf("diagnostic missing %q:\n%s", want, out)
				}
			}
		})
	}
}

func TestFor_OnAnyAppliesToEveryRole(t *testing.T) {
	newFixtureEnv(t).Run(t, func(s *httpenv.Session) {
		alice := s.Fixture[fixtureUser]()

		var post fixturePost
		c := s.Fixture[fixtureComment](fixture.For(alice).OnAny(), fixture.Into(&post))

		if c.AuthorID != alice.ID || post.AuthorID != alice.ID {
			t.Fatalf("OnAny should fill every role: comment=%+v post=%+v", c, post)
		}
	})
}

func TestBare_CreatesOnlyCalledEntity(t *testing.T) {
	for _, tc := range []struct {
		name   string
		create func(s *httpenv.Session, closure *fixture.Closure) int
	}{
		{"required link", func(s *httpenv.Session, closure *fixture.Closure) int {
			return s.Fixture[fixturePost](fixture.Bare(), fixture.Record(closure)).AuthorID
		}},
		{"deferred link", func(s *httpenv.Session, closure *fixture.Closure) int {
			return s.Fixture[fixtureCompany](fixture.Bare(), fixture.Record(closure)).OwnerID
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			newFixtureEnv(t).Run(t, func(s *httpenv.Session) {
				var closure fixture.Closure
				if fk := tc.create(s, &closure); fk != 0 {
					t.Fatalf("Bare should leave the foreign key unset, got %d", fk)
				}
				if closure.Len() != 1 {
					t.Fatalf("Bare should create exactly one entity, got %d", closure.Len())
				}
			})
		})
	}
}

func TestBare_StillLinksParentGivenByFor(t *testing.T) {
	// The Bare option means "create no entity that I did not name". It does not
	// mean "set no link".
	newFixtureEnv(t).Run(t, func(s *httpenv.Session) {
		alice := s.Fixture[fixtureUser]()
		attached := s.Fixture[fixturePost](fixture.Bare(), fixture.For(alice))
		if attached.AuthorID != alice.ID {
			t.Fatalf("Bare should still wire a pinned parent: %+v", attached)
		}
	})
}

func TestRecord_ListsEveryCreatedEntity(t *testing.T) {
	newFixtureEnv(t).Run(t, func(s *httpenv.Session) {
		var closure fixture.Closure
		c := s.Fixture[fixtureComment](fixture.Record(&closure))

		if closure.Len() != 4 {
			t.Fatalf("want 4 created entities, got %d: %+v", closure.Len(), maps.Collect(closure.All()))
		}
		users := fixture.Created[fixtureUser](&closure)
		if len(users) != 2 || users[0].ID == users[1].ID {
			t.Fatalf("want 2 distinct users, got %+v", users)
		}
		if got := fixture.Created[fixtureComment](&closure); len(got) != 1 || got[0].ID != c.ID {
			t.Fatalf("want the returned comment in the closure, got %+v", got)
		}
	})
}

func TestTryFixture_ReturnsFailure(t *testing.T) {
	newFixtureEnv(t).Run(t, func(s *httpenv.Session) {
		type unregistered struct{ ID int }
		if _, err := s.TryFixture[unregistered](); err == nil {
			t.Fatal("expected an error for an unregistered type")
		} else if !strings.Contains(err.Error(), "no fixture factory registered") {
			t.Fatalf("unexpected error: %v", err)
		}

		_, err := s.TryFixture[fixturePost](fixture.Set(func(a *fixtureAccount) { a.Balance = 1 }))
		if err == nil || !strings.Contains(err.Error(), "never applied") {
			t.Fatalf("expected a dead-option error, got %v", err)
		}

		p, err := s.TryFixture[fixturePost]()
		if err != nil || p.AuthorID == 0 {
			t.Fatalf("expected a wired post, got %+v %v", p, err)
		}
	})
}

// 2 or more stores can hold the same entity type. The next tests use 3 forms
// of this data:
//
//   - Data in shards: each call selects the store with In.
//   - Copies of the data: Primary sets a default store.
//   - Data with parts in different stores: a writer gives each store its own
//     part.

func TestFixture_AmbiguousStoreRequiresChoice(t *testing.T) {
	// With data in shards, no default store is correct, so a call without a
	// store must fail. The call must not select a random store.
	_, out := dokimetest.FailedOutput(func(t *testing.T) {
		newTwoStoreEnv(t).Run(t, func(s *httpenv.Session) { s.Fixture[fixtureUser]() })
	})
	for _, want := range []string{
		"can be created by 2 stores", "fixture.In[StoreType]", "dokime.Primary()",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("diagnostic missing %q:\n%s", want, out)
		}
	}
}

func TestIn_SelectsStore(t *testing.T) {
	newTwoStoreEnv(t).Run(t, func(s *httpenv.Session) {
		if u := s.Fixture[fixtureUser](fixture.In[*mapStore]("secondary")); u.Name != "from-secondary" {
			t.Fatalf("In should select the named store: %+v", u)
		}
		if u := s.Fixture[fixtureUser](fixture.In[*mapStore]("")); u.Name != "from-primary" {
			t.Fatalf("In should select the default-named store: %+v", u)
		}
	})
}

func TestPrimary_DeclaresDefaultStore(t *testing.T) {
	newTwoStoreEnv(t, dokime.Primary()).Run(t, func(s *httpenv.Session) {
		if u := s.Fixture[fixtureUser](); u.Name != "from-primary" {
			t.Fatalf("Primary should be the default: %+v", u)
		}
		if u := s.Fixture[fixtureUser](fixture.In[*mapStore]("secondary")); u.Name != "from-secondary" {
			t.Fatalf("In should override Primary: %+v", u)
		}
	})
}

// fixtureDocument is data with parts in different stores: a row with metadata
// and the bytes of the file.
type fixtureDocument struct {
	ID   int
	Name string
	URL  string // The writer of the second store sets this field.
}

func newSplitStoreEnv(t *testing.T) (*httpenv.Environment, *mapStore) {
	t.Helper()
	blobs := newMapStore()
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
		dokime.WithStore(newMapStore(),
			fixtureOf(func(v *fixtureDocument) { v.ID, v.Name = 7, "report" }),
		),
		dokime.WithStore(blobs,
			dokime.WithName("blobs"),
			dokime.WithWriter(func(_ context.Context, b *mapStore, d *fixtureDocument) error {
				d.URL = fmt.Sprintf("blob://%d", d.ID)
				b.Set(d.URL, d.Name)
				return nil
			}),
		),
	)
	if err != nil {
		t.Fatal(err)
	}
	return env, blobs
}

func TestWithWriter_PersistsOwnPart(t *testing.T) {
	env, blobs := newSplitStoreEnv(t)
	env.Run(t, func(s *httpenv.Session) {
		d := s.Fixture[fixtureDocument]()

		if d.URL != "blob://7" {
			t.Fatalf("the writer should have enriched the value: %+v", d)
		}
		if v, ok := blobs.Get("blob://7"); !ok || v != "report" {
			t.Fatalf("the writer should have persisted its part: %q %v", v, ok)
		}
	})
}

// scenarioBlog gives the options of its caller to other calls through 1
// Forwarded value.
func scenarioBlog(s *httpenv.Session, opts ...fixture.Option) fixtureBlog {
	fwd := dokime.Forwarded(s, opts)
	author := s.Fixture[fixtureUser](fwd)
	return fixtureBlog{Author: author, Posts: s.FixtureN[fixturePost](2, fixture.For(author), fwd)}
}

func TestForwarded_OptionsReachRightCall(t *testing.T) {
	newFixtureEnv(t).Run(t, func(s *httpenv.Session) {
		blog := scenarioBlog(s,
			fixture.Set(func(u *fixtureUser) { u.Name = "alice" }),
			fixture.Set(func(p *fixturePost) { p.Title = "under test" }),
		)

		if blog.Author.Name != "alice" {
			t.Fatalf("the user option did not reach the user call: %+v", blog.Author)
		}
		if blog.Posts[0].Title != "under test" || blog.Posts[1].Title != "under test" {
			t.Fatalf("the post option did not reach the post call: %+v", blog.Posts)
		}
		if blog.Posts[0].AuthorID != blog.Author.ID {
			t.Fatalf("the helper's own wiring broke: %+v", blog.Posts)
		}
	})
}

type (
	fwdWidget struct{ ID int }
	fwdGadget struct{ ID int }
)

func newWidgetGadgetEnv(t *testing.T) *httpenv.Environment {
	t.Helper()
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
		dokime.WithStore(newMapStore(),
			dokime.WithName("a"),
			fixtureOf(func(v *fwdWidget) { v.ID = 1 }),
		),
		dokime.WithStore(newMapStore(),
			dokime.WithName("b"),
			fixtureOf(func(v *fwdGadget) { v.ID = 2 }),
		),
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestForwarded_ReportsOptionNoCallApplied(t *testing.T) {
	// The dokime.Forwarded value reports such an option, not a call.
	for _, tc := range []struct {
		name    string
		env     func(t *testing.T) *httpenv.Environment
		fn      func(s *httpenv.Session)
		want    []string
		notWant string
	}{
		{
			name: "through helper",
			fn: func(s *httpenv.Session) {
				scenarioBlog(s, fixture.Set(func(a *fixtureAccount) { a.Balance = 1 }))
			},
			want: []string{"forwarded options never applied by any call", "fixture.Set(dokime_test.fixtureAccount)"},
		},
		{
			name: "value never passed",
			fn: func(s *httpenv.Session) {
				_ = dokime.Forwarded(s,
					[]fixture.Option{fixture.Set(func(c *fixtureCategory) { c.Name = "x" })})
			},
			want: []string{"fixture.Set(dokime_test.fixtureCategory)"},
		},
		{
			name: "nested Forwarded",
			fn: func(s *httpenv.Session) {
				inner := dokime.Forwarded(s, []fixture.Option{
					fixture.Set(func(a *fixtureAccount) { a.Balance = 1 }),
				})
				s.Fixture[fixturePost](dokime.Forwarded(s, []fixture.Option{inner}))
			},
			want: []string{"fixture.Set(dokime_test.fixtureAccount)"},
		},
		{
			// The report names only the member that no call applied.
			name: "member of a Preset",
			fn: func(s *httpenv.Session) {
				scenarioBlog(s, fixture.Preset(
					fixture.Set(func(u *fixtureUser) { u.Name = "alice" }),
					fixture.Set(func(a *fixtureAccount) { a.Balance = 1 }),
				))
			},
			want:    []string{"fixture.Set(dokime_test.fixtureAccount)"},
			notWant: "fixture.Set(dokime_test.fixtureUser)",
		},
		{
			name: "In of a store without the type",
			env:  newWidgetGadgetEnv,
			fn: func(s *httpenv.Session) {
				fwd := dokime.Forwarded(s, []fixture.Option{fixture.In[*mapStore]("b")})
				s.Fixture[fwdWidget](fwd)
			},
			want: []string{`fixture.In(*dokime_test.mapStore("b"))`},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			newEnv := tc.env
			if newEnv == nil {
				newEnv = newFixtureEnv
			}
			failed, out := dokimetest.FailedOutput(func(t *testing.T) {
				newEnv(t).Run(t, tc.fn)
			})
			if !failed {
				t.Fatal("expected the unused option to fail the test")
			}
			for _, want := range tc.want {
				if !strings.Contains(out, want) {
					t.Fatalf("diagnostic missing %q:\n%s", want, out)
				}
			}
			if tc.notWant != "" && strings.Contains(out, tc.notWant) {
				t.Fatalf("the applied option %q must not be reported:\n%s", tc.notWant, out)
			}
		})
	}
}

func TestForwarded_AppliesOptionsOfNestedForwarded(t *testing.T) {
	newFixtureEnv(t).Run(t, func(s *httpenv.Session) {
		// The outer value must keep the marks of the inner value, because the
		// inner value reports its options.
		inner := dokime.Forwarded(s, []fixture.Option{
			fixture.Set(func(u *fixtureUser) { u.Name = "alice" }),
		})
		outer := dokime.Forwarded(s, []fixture.Option{inner})

		var author fixtureUser
		s.Fixture[fixturePost](outer, fixture.Into(&author))
		if author.Name != "alice" {
			t.Fatalf("the nested option did not apply: %+v", author)
		}
	})
}

func TestForwarded_InAppliesOnlyWhereStoreHasType(t *testing.T) {
	newWidgetGadgetEnv(t).Run(t, func(s *httpenv.Session) {
		fwd := dokime.Forwarded(s, []fixture.Option{fixture.In[*mapStore]("b")})
		// Store "b" has no fwdWidget, so the In option applies only to the
		// second call.
		s.Fixture[fwdWidget](fwd)
		s.Fixture[fwdGadget](fwd)
	})
}

func TestForwarded_AllowsOptionsWithoutTarget(t *testing.T) {
	// An option that applies to no entity type always applies, so a
	// Forwarded value must not report it as unused.
	newFixtureEnv(t).Run(t, func(s *httpenv.Session) {
		var closure fixture.Closure
		fwd := dokime.Forwarded(s,
			[]fixture.Option{fixture.Bare(), fixture.Record(&closure)})

		p := s.Fixture[fixturePost](fwd)
		if p.AuthorID != 0 {
			t.Fatalf("Bare should have reached the call through the bundle: %+v", p)
		}
		if closure.Len() != 1 {
			t.Fatalf("Record should have reached the call through the bundle: %d", closure.Len())
		}
	})
}

// sharedAdmin is a shared option. If 1 call changes the option with On, the
// next call must not get the change.
//
//nolint:gochecknoglobals // The test checks that a shared option is safe.
var sharedAdmin = fixture.Set(func(u *fixtureUser) { u.Admin = true })

func TestOn_LeavesSharedOptionUnchanged(t *testing.T) {
	newFixtureEnv(t).Run(t, func(s *httpenv.Session) {
		var commenter fixtureUser
		s.Fixture[fixtureComment](sharedAdmin.On(commentAuthor), fixture.Into(&commenter).On(commentAuthor))
		if !commenter.Admin {
			t.Fatalf("the refined option should have applied: %+v", commenter)
		}

		if u := s.Fixture[fixtureUser](sharedAdmin); !u.Admin {
			t.Fatalf("the shared option should be unrefined: %+v", u)
		}

		alice := s.Fixture[fixtureUser]()
		pin := fixture.For(alice)
		s.Fixture[fixtureComment](pin.On(commentAuthor))
		if c := s.Fixture[fixtureComment](pin.OnAny()); c.AuthorID != alice.ID {
			t.Fatalf("OnAny on a copy should still pin alice: %+v", c)
		}
	})
}

func TestFixtureTree_BuildsHierarchy(t *testing.T) {
	cases := []struct {
		depth, branching, nodes, parents int
	}{
		{1, 2, 2, 1},  // The root and 2 entities.
		{2, 2, 6, 3},  // The root and 2 + 4 entities.
		{3, 2, 14, 7}, // The root and 2 + 4 + 8 entities.
		{2, 3, 12, 4}, // The root and 3 + 9 entities.
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("depth%d_branch%d", tc.depth, tc.branching), func(t *testing.T) {
			newFixtureEnv(t).Run(t, func(s *httpenv.Session) {
				root := s.Fixture[fixtureCategory]()
				all := s.FixtureTree(root, tc.depth, tc.branching)

				if len(all) != tc.nodes {
					t.Fatalf("want %d descendants, got %d", tc.nodes, len(all))
				}
				if got := distinctParents(all); got != tc.parents {
					t.Fatalf("want %d distinct parents, got %d", tc.parents, got)
				}
				assertNoOrphans(t, root, all)
			})
		})
	}
}

func assertNoOrphans(t *testing.T, root fixtureCategory, all []fixtureCategory) {
	t.Helper()
	ids := map[int]bool{root.ID: true}
	for _, c := range all {
		ids[c.ID] = true
	}
	for _, c := range all {
		if !ids[c.ParentID] {
			t.Fatalf("orphan: %+v", c)
		}
	}
}

func TestFixtureTree_AppliesOptionsAtEveryLevel(t *testing.T) {
	newFixtureEnv(t).Run(t, func(s *httpenv.Session) {
		root := s.Fixture[fixtureCategory]()
		all := s.FixtureTree(root, 2, 2, fixture.Set(func(c *fixtureCategory) { c.Name = "tagged" }))
		if len(all) != 6 {
			t.Fatalf("want 6 descendants, got %d", len(all))
		}
		for _, c := range all {
			if c.Name != "tagged" {
				t.Fatalf("option did not reach every level: %+v", c)
			}
		}
	})
}

func TestFixtureTree_EmptyTreeReportsNoUnusedOption(t *testing.T) {
	// The depth usually comes from a table, which includes the value 0.
	newFixtureEnv(t).Run(t, func(s *httpenv.Session) {
		root := s.Fixture[fixtureCategory]()
		tag := fixture.Set(func(c *fixtureCategory) { c.Name = "tagged" })

		if got := s.FixtureTree(root, 0, 2, tag); got != nil {
			t.Fatalf("depth 0 should create nothing, got %+v", got)
		}
		if got := s.FixtureTree(root, 3, 0, tag); got != nil {
			t.Fatalf("branching 0 should create nothing, got %+v", got)
		}
	})
}

func TestFixtureTree_RejectsOptionOfOwnType(t *testing.T) {
	// FixtureTree must fail at the start, so dokime.Forwarded does not report
	// the option later with a wrong reason.
	for _, tc := range []struct {
		name string
		wrap func(fixture.Option) fixture.Option
	}{
		{name: "direct", wrap: func(o fixture.Option) fixture.Option { return o }},
		{name: "in Preset", wrap: func(o fixture.Option) fixture.Option { return fixture.Preset(o) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, out := dokimetest.FailedOutput(func(t *testing.T) {
				newFixtureEnv(t).Run(t, func(s *httpenv.Session) {
					root := s.Fixture[fixtureCategory]()
					other := s.Fixture[fixtureCategory]()
					s.FixtureTree(root, 2, 2, tc.wrap(fixture.For(other)))
				})
			})
			for _, want := range []string{
				"pins dokime_test.fixtureCategory, the tree's own type",
				"could never apply", "as root instead",
			} {
				if !strings.Contains(out, want) {
					t.Fatalf("diagnostic missing %q:\n%s", want, out)
				}
			}
		})
	}
}

// treeCat is a tree type with a second link.
type treeCat struct{ ID, ParentID, OwnerID int }

type treeOwner struct{ ID int }

func newTreeOwnerEnv(t *testing.T) *httpenv.Environment {
	t.Helper()
	seq := 0
	id := func() int { seq++; return seq }
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
		dokime.WithStore(newMapStore(),
			fixtureOf(func(v *treeCat) { v.ID = id() }),
			fixtureOf(func(v *treeOwner) { v.ID = id() }),
		),
		dokime.WithLink(func(c *treeCat, p treeCat) { c.ParentID = p.ID }),
		dokime.WithLink(func(c *treeCat, o treeOwner) { c.OwnerID = o.ID }, fixture.Required()),
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestFixtureTree_ResolvesOtherParentsPerLevel(t *testing.T) {
	newTreeOwnerEnv(t).Run(t, func(s *httpenv.Session) {
		root := s.Fixture[treeCat]()
		all := s.FixtureTree(root, 2, 2)

		// The 6 entities come from 3 FixtureN calls. Siblings share an owner,
		// so there are 3 owners.
		owners := map[int]bool{}
		for _, c := range all {
			owners[c.OwnerID] = true
		}
		if len(all) != 6 || len(owners) != 3 {
			t.Fatalf("want 6 nodes over 3 owners, got %d nodes and %d owners", len(all), len(owners))
		}

		o := s.Fixture[treeOwner]()
		root2 := s.Fixture[treeCat](fixture.For(o))
		pinned := map[int]bool{}
		for _, c := range s.FixtureTree(root2, 2, 2, fixture.For(o)) {
			pinned[c.OwnerID] = true
		}
		if len(pinned) != 1 {
			t.Fatalf("pinning should unify the owner, got %d", len(pinned))
		}
	})
}

func TestInto_RejectsNilDestination(t *testing.T) {
	defer func() {
		r := recover()
		if r == nil || !strings.Contains(fmt.Sprint(r), "destination must not be nil") {
			t.Fatalf("expected a nil-destination panic, got %v", r)
		}
	}()
	var dst *fixtureUser
	fixture.Into(dst)
}

func TestFixtureN_ZeroCreatesNothing(t *testing.T) {
	newFixtureEnv(t).Run(t, func(s *httpenv.Session) {
		// The value 0 for n can come from a table, so FixtureN must not report
		// the options.
		got := s.FixtureN[fixturePost](0, fixture.Set(func(p *fixturePost) { p.Title = "x" }))
		if len(got) != 0 {
			t.Fatalf("n=0 should create nothing, got %+v", got)
		}
	})
}

func TestTryFixtureN_RejectsNegativeCount(t *testing.T) {
	newFixtureEnv(t).Run(t, func(s *httpenv.Session) {
		if got, err := s.TryFixtureN[fixturePost](2); err != nil || len(got) != 2 {
			t.Fatalf("n=2: got %+v %v", got, err)
		}
		if _, err := s.TryFixtureN[fixturePost](-1); err == nil ||
			!strings.Contains(err.Error(), "must be >= 0") {
			t.Fatalf("expected a negative-n error, got %v", err)
		}
	})
}

func TestDeferred_AcceptsPinnedParent(t *testing.T) {
	newFixtureEnv(t).Run(t, func(s *httpenv.Session) {
		e := s.Fixture[fixtureEmployee]()
		c := s.Fixture[fixtureCompany](fixture.Via(companyOwner, e))

		if c.OwnerID != e.ID {
			t.Fatalf("pinned owner not wired by the deferred pass: %+v %+v", c, e)
		}
	})
}

func TestDeferred_SetsDeferredLinksOfDeferredParent(t *testing.T) {
	type chainC struct{ ID int }
	type chainB struct{ ID, AID, CID int }
	type chainA struct{ ID, BID int }

	seq := 0
	id := func() int { seq++; return seq }
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
		dokime.WithStore(newMapStore(),
			dokime.WithFixture(func(_ context.Context, _ *mapStore, mod func(*chainA)) (chainA, error) {
				v := chainA{ID: id()}
				mod(&v)
				return v, nil
			}),
			dokime.WithFixture(func(_ context.Context, _ *mapStore, mod func(*chainB)) (chainB, error) {
				v := chainB{ID: id()}
				mod(&v)
				return v, nil
			}),
			dokime.WithFixture(func(_ context.Context, _ *mapStore, mod func(*chainC)) (chainC, error) {
				v := chainC{ID: id()}
				mod(&v)
				return v, nil
			}),
			dokime.WithUpdate(func(_ context.Context, _ *mapStore, _ *chainA) error { return nil }),
			dokime.WithUpdate(func(_ context.Context, _ *mapStore, _ *chainB) error { return nil }),
		),
		// The types A and B are a cycle. B also has a deferred link to C, a
		// third type. Thus the entities that dokime creates for the deferred
		// link of A need their own deferred step.
		dokime.WithLink(func(a *chainA, b chainB) { a.BID = b.ID }, fixture.Deferred()),
		dokime.WithLink(func(b *chainB, a chainA) { b.AID = a.ID }, fixture.Required()),
		dokime.WithLink(func(b *chainB, c chainC) { b.CID = c.ID }, fixture.Deferred()),
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *httpenv.Session) {
		var b chainB
		a := s.Fixture[chainA](fixture.Into(&b))

		if a.BID != b.ID {
			t.Fatalf("first deferred pass not wired: %+v %+v", a, b)
		}
		if b.AID != a.ID {
			t.Fatalf("B should point back at the A that started the call: %+v %+v", b, a)
		}
		if b.CID == 0 {
			t.Fatalf("B's own deferred link should get its own pass: %+v", b)
		}
	})
}

func TestFixture_StoreFunctionErrorFailsCall(t *testing.T) {
	type item struct{ ID int }
	type updParent struct{ ID int }
	type updChild struct{ ID, ParentID int }

	newEnv := func(t *testing.T, opts ...dokime.EnvironmentOption) *httpenv.Environment {
		t.Helper()
		env, err := httpenv.New(
			func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
			opts...)
		if err != nil {
			t.Fatal(err)
		}
		return env
	}

	for _, tc := range []struct {
		name string
		env  func(t *testing.T) *httpenv.Environment
		call func(s *httpenv.Session) error
		want []string
	}{
		{
			name: "factory",
			env: func(t *testing.T) *httpenv.Environment {
				return newEnv(t, dokime.WithStore(newMapStore(),
					dokime.WithFixture(func(_ context.Context, _ *mapStore, _ func(*item)) (item, error) {
						return item{}, errors.New("factory boom")
					}),
				))
			},
			call: func(s *httpenv.Session) error { _, err := s.TryFixture[item](); return err },
			want: []string{"factory boom"},
		},
		{
			name: "update",
			env: func(t *testing.T) *httpenv.Environment {
				return newEnv(t,
					dokime.WithStore(newMapStore(),
						fixtureOf(func(v *updParent) { v.ID = 1 }),
						fixtureOf(func(v *updChild) { v.ID = 2 }),
						dokime.WithUpdate(func(_ context.Context, _ *mapStore, _ *updChild) error {
							return errors.New("update boom")
						}),
					),
					dokime.WithLink(func(c *updChild, p updParent) { c.ParentID = p.ID }, fixture.Deferred()),
				)
			},
			call: func(s *httpenv.Session) error { _, err := s.TryFixture[updChild](); return err },
			want: []string{"error updating", "update boom"},
		},
		{
			name: "writer",
			env: func(t *testing.T) *httpenv.Environment {
				return newEnv(t,
					dokime.WithStore(newMapStore(), fixtureOf(func(v *fixtureDocument) { v.ID = 7 })),
					dokime.WithStore(newMapStore(),
						dokime.WithName("blobs"),
						dokime.WithWriter(func(_ context.Context, _ *mapStore, _ *fixtureDocument) error {
							return errors.New("write boom")
						}),
					),
				)
			},
			call: func(s *httpenv.Session) error { _, err := s.TryFixture[fixtureDocument](); return err },
			want: []string{"error writing", `"blobs"`, "write boom"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.env(t).Run(t, func(s *httpenv.Session) {
				err := tc.call(s)
				if err == nil {
					t.Fatal("expected the call to fail")
				}
				for _, want := range tc.want {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("error %q does not contain %q", err, want)
					}
				}
			})
		})
	}
}

func TestSetEach_VariesSiblingsNotSharedParent(t *testing.T) {
	newFixtureEnv(t).Run(t, func(s *httpenv.Session) {
		var post fixturePost
		comments := s.FixtureN[fixtureComment](3,
			fixture.SetEach(func(c *fixtureComment, i int) { c.Body = fmt.Sprintf("c-%d", i) }),
			fixture.SetEach(func(p *fixturePost, i int) { p.Title = fmt.Sprintf("p-%d", i) }),
			fixture.Into(&post),
		)

		if len(comments) != 3 {
			t.Fatalf("got %d comments, want 3", len(comments))
		}
		for i, c := range comments {
			if c.Body != fmt.Sprintf("c-%d", i) {
				t.Fatalf("sibling %d not varied: %+v", i, c)
			}
			if c.PostID != post.ID {
				t.Fatalf("siblings should share the one post: %+v", comments)
			}
		}
		if post.Title != "p-0" {
			t.Fatalf("the shared parent is resolved once, at index 0: %+v", post)
		}
	})
}

func TestInto_FixtureNCapturesLastSibling(t *testing.T) {
	newFixtureEnv(t).Run(t, func(s *httpenv.Session) {
		var last fixturePost
		posts := s.FixtureN[fixturePost](3, fixture.Into(&last))

		if last.ID != posts[2].ID {
			t.Fatalf("Into should hold the entity created last: %+v of %+v", last, posts)
		}
	})
}

func TestFixtureTree_RejectsNegativeArguments(t *testing.T) {
	for _, tc := range []struct {
		name             string
		depth, branching int
	}{
		{"depth", -1, 2},
		{"branching", 2, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, out := dokimetest.FailedOutput(func(t *testing.T) {
				newFixtureEnv(t).Run(t, func(s *httpenv.Session) {
					root := s.Fixture[fixtureCategory]()
					s.FixtureTree(root, tc.depth, tc.branching)
				})
			})
			if !strings.Contains(out, "must be >= 0") {
				t.Fatalf("expected a negative-size failure, got:\n%s", out)
			}
		})
	}
}

func TestPreset_AppliesEachMember(t *testing.T) {
	// The value needs no session, so a package-level variable can hold it.
	preset := fixture.Preset(
		fixture.Set(func(u *fixtureUser) { u.Name = "alice" }),
		fixture.Set(func(p *fixturePost) { p.Title = "under test" }),
	)
	newFixtureEnv(t).Run(t, func(s *httpenv.Session) {
		var author fixtureUser
		post := s.Fixture[fixturePost](preset, fixture.Into(&author))
		if post.Title != "under test" || author.Name != "alice" {
			t.Fatalf("the members did not apply: post=%+v author=%+v", post, author)
		}

		nested := fixture.Preset(preset, fixture.Set(func(p *fixturePost) { p.Title += "!" }))
		if got := s.Fixture[fixturePost](nested).Title; got != "under test!" {
			t.Fatalf("the nested members did not apply in order: %q", got)
		}
	})
}

func TestSet_LinkOverridesForeignKeyFromSet(t *testing.T) {
	// A Set function runs before the foreign keys of the links, so a link
	// overrides a foreign key value from Set.
	newFixtureEnv(t).Run(t, func(s *httpenv.Session) {
		var author fixtureUser
		post := s.Fixture[fixturePost](
			fixture.Set(func(p *fixturePost) { p.AuthorID = -1 }),
			fixture.Set(func(u *fixtureUser) { u.Name = "set-author" }),
			fixture.Into(&author),
		)
		if post.AuthorID != author.ID || author.ID <= 0 {
			t.Errorf("post author %d, want the linked author %d", post.AuthorID, author.ID)
		}
		if author.Name != "set-author" {
			t.Errorf("author name %q, want the value of the Set function", author.Name)
		}
	})
}

func TestFixture_ResolvesLinksInSubTestsAndWorkers(t *testing.T) {
	newFixtureEnv(t).Run(t, func(s *httpenv.Session) {
		s.Run("child", func(t *testing.T, s *httpenv.Session) {
			if c := s.Fixture[fixtureComment](); c.PostID <= 0 || c.AuthorID <= 0 {
				t.Errorf("comment in a sub-test without its links: %+v", c)
			}
		})
		for _, p := range s.Concurrent(4, func(_ dokime.TestingT, s *httpenv.Session, _ int) fixturePost {
			return s.Fixture[fixturePost]()
		}) {
			if p.AuthorID <= 0 {
				t.Errorf("post of a worker without its author: %+v", p)
			}
		}
	})
}

func TestFixtureTree_RecordHoldsAllEntities(t *testing.T) {
	// A Record option of FixtureTree holds every entity of the tree.
	newFixtureEnv(t).Run(t, func(s *httpenv.Session) {
		root := s.Fixture[fixtureCategory]()
		var c fixture.Closure
		all := s.FixtureTree(root, 2, 2, fixture.Record(&c))
		if got := len(fixture.Created[fixtureCategory](&c)); got != len(all) {
			t.Fatalf("FixtureTree created %d entities, but Record holds %d", len(all), got)
		}
	})
}

func TestForwarded_RecordHoldsAllCalls(t *testing.T) {
	// A Record option through Forwarded holds the entities of every call of the
	// group. A Record
	// option that a call gets directly holds only the entities of that call.
	newFixtureEnv(t).Run(t, func(s *httpenv.Session) {
		var c fixture.Closure
		blog := scenarioBlog(s, fixture.Record(&c))
		if got := fixture.Created[fixtureUser](&c); len(got) != 1 || got[0].ID != blog.Author.ID {
			t.Errorf("users in closure = %+v, want the author %+v", got, blog.Author)
		}
		if got := fixture.Created[fixturePost](&c); len(got) != 2 {
			t.Errorf("posts in closure = %d, want 2", len(got))
		}

		var direct fixture.Closure
		s.Fixture[fixturePost](fixture.Record(&direct))
		s.Fixture[fixtureUser](fixture.Record(&direct))
		if got := direct.Len(); got != 1 {
			t.Errorf("a direct Record holds %d entities after 2 calls, want only the 1 entity of the last call", got)
		}
	})
}

type (
	shardCompany  struct{ ID, OwnerID int }
	shardEmployee struct{ ID, CoID int }
)

// newShardEnv creates an environment with the stores "a" and "b". Both stores
// have a fixture for shardCompany. The store "b" is its primary store. The
// company has a Deferred owner link. Only the store that gets updateIn has an
// update function for shardCompany.
func newShardEnv(updateIn string) error {
	update := func(name string) []dokime.StoreOption {
		if name != updateIn {
			return nil
		}
		return []dokime.StoreOption{
			dokime.WithUpdate(func(context.Context, *mapStore, *shardCompany) error { return nil }),
		}
	}
	_, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
		dokime.WithStore(newMapStore(), append([]dokime.StoreOption{
			dokime.WithName("a"),
			fixtureOf(func(*shardCompany) {}),
			fixtureOf(func(*shardEmployee) {}),
		}, update("a")...)...),
		dokime.WithStore(newMapStore(), append([]dokime.StoreOption{
			dokime.WithName("b"),
			fixtureOf(func(*shardCompany) {}, dokime.Primary()),
		}, update("b")...)...),
		dokime.WithLink(func(e *shardEmployee, c shardCompany) { e.CoID = c.ID }, fixture.Required()),
		dokime.WithLink(func(c *shardCompany, e shardEmployee) { c.OwnerID = e.ID },
			fixture.Role("owner"), fixture.Deferred()),
	)
	return err
}

func TestDeferred_NeedsUpdateInPrimaryStore(t *testing.T) {
	// The primary store of the child is "b". A call without fixture.In can only
	// update the entity in that store, so the store that sorts first does not
	// count.
	for _, tc := range []struct {
		updateIn string
		wantErr  bool
	}{
		{updateIn: "b", wantErr: false},
		{updateIn: "a", wantErr: true},
	} {
		t.Run("WithUpdate in "+tc.updateIn, func(t *testing.T) {
			if err := newShardEnv(tc.updateIn); (err != nil) != tc.wantErr {
				t.Errorf("err = %v, want an error: %v", err, tc.wantErr)
			}
		})
	}
}

func TestClosure_AllGivesEachCreatedEntityWithIndex(t *testing.T) {
	newFixtureEnv(t).Run(t, func(s *httpenv.Session) {
		var closure fixture.Closure
		comment := s.Fixture[fixtureComment](fixture.Record(&closure))

		var indexes []int
		var last fixture.ClosureEntry
		for i, e := range closure.All() {
			indexes = append(indexes, i)
			last = e
		}
		if len(indexes) != closure.Len() || indexes[len(indexes)-1] != closure.Len()-1 {
			t.Errorf("indexes = %v, want 0 to %d", indexes, closure.Len()-1)
		}
		// The entity that the call returns comes last, after its parents.
		if got, ok := last.Value.(fixtureComment); !ok || got.ID != comment.ID {
			t.Errorf("last entity = %+v, want the comment %+v", last.Value, comment)
		}

		visited := 0
		for range closure.All() {
			visited++
			break
		}
		if visited != 1 {
			t.Errorf("the loop visited %d entities after break, want 1", visited)
		}
	})
}
