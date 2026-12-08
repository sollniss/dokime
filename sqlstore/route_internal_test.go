package sqlstore

import (
	"database/sql"
	"errors"
	"sync"
	"testing"
)

func TestRouteDB_ConcurrentTeardown(t *testing.T) {
	d := routeDriver{store: t.Name()}
	want := new(sql.DB) // trackRunning and db only use the pointer's identity.
	ctx := t.Context()
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			for range 2000 {
				got, err := d.db(ctx)
				if errors.Is(err, errNoTest) {
					continue
				}
				if err != nil || got != want {
					t.Errorf("lookup during teardown = (%p, %v), want %p or errNoTest", got, err, want)
					return
				}
			}
		})
	}
	for range 2000 {
		var end func()
		trackRunning(func(f func()) { end = f }, d.store, want, t.Name())
		end()
	}
	wg.Wait()
}
