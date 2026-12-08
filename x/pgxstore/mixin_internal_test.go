package pgxstore

import (
	"testing"

	"github.com/sollniss/dokime"
)

type poolSession struct {
	dokime.SessionBase[*poolSession]
	PoolMixin
}

func TestMixin_PoolReturnsPoolOfSession(t *testing.T) {
	env, err := dokime.NewCustomEnvironment(func(*testing.T, *dokime.FactoryContext) *poolSession {
		return &poolSession{}
	}, newFakeStore(t, &fakeAdmin{}))
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *poolSession) {
		if s.Pool() != Pool(s) {
			t.Error("Pool of the mixin differs from the function Pool")
		}
		s.Run("child", func(t *testing.T, child *poolSession) {
			if child.Pool() != Pool(child) {
				t.Error("Pool of the mixin differs in the sub-test")
			}
		})
	})
}
