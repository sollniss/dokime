// This file contains Of, the HTML assertions for a body outside a dokime
// response.

package htmlq

import (
	"strings"

	"github.com/sollniss/dokime/assertion"
	"github.com/sollniss/dokime/ext"
)

// maxDumpBody is the number of bytes of the body that the failure message of
// a [Value] shows.
const maxDumpBody = 4096

// Value is an HTML document that is not the body of a dokime response. Its
// assertions are the assertions of [HTMLExt].
type Value struct {
	HTMLExt[*Value]
}

// Of returns a [Value] for the HTML document in body. Of needs no session. A
// failed assertion fails the test t. After a failure, the later assertions
// on the same Value do nothing, as on a response. The failure message shows
// the body.
func Of(t assertion.TestingT, body []byte) *Value {
	v := &Value{}
	v.MixinBase = &ext.MixinBase[*Value]{
		Payload: &assertion.Payload{T: t, Body: body},
		Owner:   v,
		Chain:   assertion.NewChain(t, "htmlq.Of").WithDump(func() string { return dumpBody(body) }),
	}
	return v
}

// dumpBody returns the body for a failure message. It cuts a long body.
func dumpBody(body []byte) string {
	if len(body) > maxDumpBody {
		return "\nbody: " + strings.ToValidUTF8(string(body[:maxDumpBody]), "") + "…"
	}
	return "\nbody: " + string(body)
}
