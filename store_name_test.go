package dokime_test

import (
	"net/http"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/statement"
)

// recordingStoreA and recordingStoreB are 2 store types that record their statements.
type (
	recordingStoreA struct{ rec *dokime.StatementRecorder }
	recordingStoreB struct{ rec *dokime.StatementRecorder }
)

// recordedStoreOptions returns the options of a store of type S with the name
// that records its statements into the field that set gets.
func recordedStoreOptions[S any](name string, set func(S, *dokime.StatementRecorder)) []dokime.StoreOption {
	return []dokime.StoreOption{
		dokime.WithName(name),
		dokime.WithStatementRecorder(
			dokime.StoreDialect{Classify: statement.GenericSQL.Classify},
			func(_ *testing.T, c *dokime.StoreRecorderContext, s S) error {
				set(s, c.Recorder())
				return nil
			},
		),
	}
}

// TestStoreHandle_StoresWithSameNameAndOtherTypesKeepOwnStatements checks that
// 2 stores of different types with the same name have separate statements
// and separate rules. A name of WithName only separates stores of the same
// type.
func TestStoreHandle_StoresWithSameNameAndOtherTypesKeepOwnStatements(t *testing.T) {
	a, b := &recordingStoreA{}, &recordingStoreB{}
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
		dokime.WithStore(a, recordedStoreOptions("main",
			func(s *recordingStoreA, r *dokime.StatementRecorder) { s.rec = r })...),
		dokime.WithStore(b, recordedStoreOptions("main",
			func(s *recordingStoreB, r *dokime.StatementRecorder) { s.rec = r })...),
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *httpenv.Session) {
		// A rule on the store of type A must not fail a statement of B.
		s.Store[*recordingStoreA]("main").On("INSERT").Fail(dokime.FaultTimeout)

		st := statement.GenericSQL.Classify(statement.Input{Text: "INSERT INTO items VALUES (1)"})
		op := b.rec.Start(s.Context(), dokime.StatementStart{Statement: st})
		beforeErr := op.Before()
		op.End(dokime.StatementEnd{Rows: 1, RowsKnown: true, Err: beforeErr})
		if beforeErr != nil {
			t.Errorf("a rule of the store of type A failed a statement of the store of type B: %v", beforeErr)
		}

		if n := s.Store[*recordingStoreA]("main").Calls("INSERT").Len(); n != 0 {
			t.Errorf("the store of type A has %d INSERT statements of the store of type B, want 0", n)
		}
		s.Store[*recordingStoreB]("main").Calls("INSERT").Count(1)
	})
}
