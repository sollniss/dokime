package engine

// Ref is the session of a value that a session holds. The environment finds
// each Ref that a session holds by value and sets it to the core of each copy
// of the session. Package ext wraps Ref as ext.SessionRef. The environment
// sets no other field of a session by its type.
type Ref[C any] struct {
	c *C
}

// NewRef returns a Ref for the core c.
func NewRef[C any](c *C) Ref[C] { return Ref[C]{c: c} }

// RefCore returns the core of r, or nil.
func RefCore[C any](r Ref[C]) *C { return r.c }

// SetRef sets the core of r.
func SetRef[C any](r *Ref[C], c *C) { r.c = c }
