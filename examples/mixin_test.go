// mixin_test.go holds the examples of the guide for a composite response with
// mixins, and for your own assertions.

package examples_test

import (
	"bytes"
	"fmt"
	"net/http"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/assertion"
	"github.com/sollniss/dokime/ext"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/x/htmlq"
	"github.com/sollniss/dokime/x/jsonq"
)

func TestNewWithResponse_ComposesMixins(t *testing.T) {
	// #region composite_response
	type MyResp struct {
		httpenv.ResponseBase[*MyResp]

		jsonq.JSONExt[*MyResp]
		htmlq.HTMLExt[*MyResp]
	}
	type Session = httpenv.ResponseSession[*MyResp]

	env, err := httpenv.NewWithResponse[*MyResp](
		func(*testing.T, *dokime.FactoryContext) http.Handler { return newHandler() },
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *Session) {
		s.App.GET("/users/alice").Expect().
			Status(http.StatusOK).
			JSON("name").String("alice")
	})
	// #endregion
}

// #region own_assertions
// BodyExt is a mixin with 1 assertion. It reads only the payload, so it works
// with the response of each protocol.
type BodyExt[Self any] struct {
	*ext.MixinBase[Self]
}

// BodyContains checks that the body contains want.
func (e *BodyExt[Self]) BodyContains(want string) Self {
	e.Payload.T.Helper()
	if e.Chain.Failed() {
		return e.Owner
	}
	if !bytes.Contains(e.Payload.Body, []byte(want)) {
		e.Chain.Derive("BodyContains").Failf("assert", "the body does not contain %q", want)
	}
	return e.Owner
}

// bodyContains is the same assertion as a function for the Check method.
func bodyContains(want string) assertion.PayloadCheck {
	return func(p *assertion.Payload) error {
		if !bytes.Contains(p.Body, []byte(want)) {
			return fmt.Errorf("the body does not contain %q", want)
		}
		return nil
	}
}

// #endregion

func TestOwnAssertions_MixinAndCheck(t *testing.T) {
	// #region own_assertions_use
	type MyResp struct {
		httpenv.ResponseBase[*MyResp]

		BodyExt[*MyResp]
	}

	env, err := httpenv.NewWithResponse[*MyResp](
		func(*testing.T, *dokime.FactoryContext) http.Handler { return newHandler() },
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.ResponseSession[*MyResp]) {
		s.App.GET("/users/alice").Expect().
			Status(http.StatusOK).
			BodyContains("alice").
			Check(bodyContains("alice"))
	})
	// #endregion
}
