// Package fixture holds the options of the fixture calls of dokime and the
// links between entity types. A fixture call creates an entity and the parent
// entities that it needs:
//
//	order := s.Fixture[Order](
//		fixture.Via(orderCustomer, alice),
//		fixture.Set(func(o *Order) { o.Total = 100 }),
//	)
//
// An option selects the entities of a call by type. An option that matches no
// entity fails the test. A link sets the foreign key of a child entity to its
// parent entity. [NewLink] creates a named link. [dokime.WithLinks] registers
// the link.
package fixture
