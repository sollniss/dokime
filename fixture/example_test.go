// Package fixture_test holds the "#example" regions that godocsync copies into
// the doc comments of package fixture. To update the doc comments, run
// godocsync -fix.
package fixture_test

import (
	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/fixture"
)

type User struct {
	ID int
}

type Post struct {
	ID     int
	UserID int
}

func _() {
	// #example NewLink
	var postAuthor = fixture.NewLink(
		func(p *Post, u User) {
			p.UserID = u.ID
		},
		fixture.Required(),
	)
	// #endexample

	_ = dokime.WithLinks(postAuthor)
}
