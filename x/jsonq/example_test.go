// This file holds the example regions that godocsync copies into the godoc
// comments, so Go compiles every example. After a change, run godocsync -fix.

package jsonq_test

import (
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/x/jsonq"
)

// #example package 1
type MyResp struct {
	httpenv.ResponseBase[*MyResp]
	jsonq.JSONExt[*MyResp]
}

// #endexample
