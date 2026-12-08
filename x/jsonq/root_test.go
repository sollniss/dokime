package jsonq_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/x/jsonq"
)

// envelopeResp reads each JSON path below the "address" object.
type envelopeResp struct {
	httpenv.ResponseBase[*envelopeResp]
	jsonq.JSONExt[*envelopeResp]
}

func (r *envelopeResp) JSONRoot() string { return "address" }

type envelopeSession struct {
	dokime.SessionBase[*envelopeSession]

	App httpenv.AppOf[*httpenv.DefaultRequest[*envelopeResp], *envelopeResp]
}

func newEnvelopeEnv(t *testing.T) *dokime.EnvironmentOf[*envelopeSession] {
	t.Helper()
	env, err := dokime.NewCustomEnvironment(
		func(_ *testing.T, s *dokime.FactoryContext) *envelopeSession {
			return &envelopeSession{
				App: httpenv.NewAppOf[*httpenv.DefaultRequest[*envelopeResp], *envelopeResp](s, handler()),
			}
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestJSONRooter_ReadsPathsBelowRoot(t *testing.T) {
	newEnvelopeEnv(t).Run(t, func(s *envelopeSession) {
		resp := s.App.GET("/user").Expect().
			JSON("city").String("Berlin").
			JSON("name").None(). // A field outside the root.
			JSON("").Equal(map[string]string{"city": "Berlin", "zip": "10115"})
		if got := resp.JSON("zip").Get().String(); got != "10115" {
			t.Errorf("zip = %q, want 10115", got)
		}
	})
}

func TestJSONRooter_FailureNamesRoot(t *testing.T) {
	failed, output := dokimetest.FailedOutput(func(t *testing.T) {
		newEnvelopeEnv(t).Run(t, func(s *envelopeSession) {
			s.App.GET("/user").Expect().Status(http.StatusOK).JSON("name").String("Alice")
		})
	})
	want := `JSON(name).String: assert: path not found below the root "address"`
	if !failed || !strings.Contains(output, want) {
		t.Errorf("failed = %v, want %q in output:\n%s", failed, want, output)
	}
}
