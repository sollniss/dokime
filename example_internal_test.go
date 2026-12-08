// This file holds the example regions of the godoc comments of unexported
// identifiers. See example_test.go for the markers.

package dokime

func _(s *Core) {
	/* #example Core.endSessionAfterBody */
	var after func()
	defer func() {
		s.endSessionAfterBody(recover(), after)
	}()
	/* #endexample */
}
