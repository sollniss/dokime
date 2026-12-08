package ext_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/ext"
	"github.com/sollniss/dokime/statement"
)

// adapterStore is the store type of a store adapter in another package.
type adapterStore struct{}

// adapterOption is the option type of that adapter.
type adapterOption struct{ name string }

func (o adapterOption) ApplyStore(*dokime.StoreConfig) error {
	return errors.New("adapterx: " + o.name + ": the option is for an adapterx store")
}

type adapterEntity struct{}

func adapterFork(_ *testing.T, _ *dokime.StoreForkContext, s *adapterStore) (*adapterStore, error) {
	return s, nil
}

func adapterDialect() dokime.StoreDialect {
	return dokime.StoreDialect{Classify: statement.GenericSQL.Classify}
}

func adapterRecorder() dokime.StoreOption {
	return dokime.WithStatementRecorder(
		adapterDialect(),
		func(*testing.T, *dokime.StoreRecorderContext, *adapterStore) error { return nil },
	)
}

func TestSplitStoreOptions_RejectsUnknownSetting(t *testing.T) {
	for _, tc := range []struct {
		name  string
		opt   dokime.StoreOption
		known ext.StoreSettings
		want  string
	}{
		{
			name: "WithOpen",
			opt: dokime.WithOpen(func(_ *testing.T, _ *dokime.StoreOpenContext[*adapterStore], s *adapterStore) (*adapterStore, error) {
				return s, nil
			}),
			known: ext.StoreSettings{Fork: true, Dialect: true},
			want:  "dokime.WithOpen is not supported: a store of type *ext_test.adapterStore does not accept an option for its open function",
		},
		{
			name:  "WithFork",
			opt:   dokime.WithFork(adapterFork),
			known: ext.StoreSettings{Open: true, Dialect: true},
			want:  "dokime.WithFork is not supported: a store of type *ext_test.adapterStore does not accept an option for its fork function",
		},
		{
			name: "WithSnapshotFork",
			opt: dokime.WithSnapshotFork(
				adapterFork,
				func(*testing.T, *dokime.StoreForkContext, *adapterStore, *adapterStore) error { return nil },
			),
			want: "dokime.WithSnapshotFork is not supported: " +
				"a store of type *ext_test.adapterStore does not accept an option for its fork function",
		},
		{
			name:  "WithDialect",
			opt:   dokime.WithDialect(adapterDialect()),
			known: ext.StoreSettings{Open: true, Fork: true},
			want:  "dokime.WithDialect is not supported: a store of type *ext_test.adapterStore does not accept an option for its dialect",
		},
		{
			name:  "WithStatementRecorder has no field",
			opt:   adapterRecorder(),
			known: ext.StoreSettings{Open: true, Fork: true, Dialect: true},
			want: "dokime.WithStatementRecorder is not supported: " +
				"a store of type *ext_test.adapterStore does not accept an option for its statement recorder",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ext.SplitStoreOptions[*adapterStore, adapterOption]([]dokime.StoreOption{tc.opt}, tc.known)
			if err == nil || err.Error() != tc.want {
				t.Errorf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestSplitStoreOptions_RejectsFirstSettingOfCompositeOption(t *testing.T) {
	// The option sets the fork function before the open function. The error
	// names the open function, the first setting in the order of the fields.
	preset := dokime.StoreOptionFunc(func(sc *dokime.StoreConfig) error {
		if err := dokime.WithFork(adapterFork).ApplyStore(sc); err != nil {
			return err
		}
		return dokime.WithOpen(
			func(_ *testing.T, _ *dokime.StoreOpenContext[*adapterStore], s *adapterStore) (*adapterStore, error) {
				return s, nil
			},
		).ApplyStore(sc)
	})
	for range 20 {
		_, err := ext.SplitStoreOptions[*adapterStore, adapterOption]([]dokime.StoreOption{preset}, ext.StoreSettings{})
		if err == nil || !strings.Contains(err.Error(), "dokime.WithOpen is not supported") {
			t.Fatalf("error = %v, want the error of the open function", err)
		}
	}
}

func TestSplitStoreOptions_ReportsKnownSettings(t *testing.T) {
	so, err := ext.SplitStoreOptions[*adapterStore, adapterOption]([]dokime.StoreOption{
		adapterOption{name: "WithX"},
		dokime.WithName("main"),
		dokime.WithFork(adapterFork),
		dokime.WithDialect(adapterDialect()),
	}, ext.StoreSettings{Open: true, Fork: true, Dialect: true})
	if err != nil {
		t.Fatalf("SplitStoreOptions: %v", err)
	}
	if len(so.Own) != 1 || so.Own[0].name != "WithX" {
		t.Errorf("Own = %v, want the option WithX", so.Own)
	}
	if len(so.Rest) != 3 {
		t.Errorf("Rest has %d options, want 3", len(so.Rest))
	}
	if so.Name != "main" {
		t.Errorf("Name = %q, want %q", so.Name, "main")
	}
	if so.Dialect.Classify == nil {
		t.Error("Dialect has no Classify function, want the dialect of WithDialect")
	}
	if want := (ext.StoreSettings{Fork: true, Dialect: true}); so.Settings != want {
		t.Errorf("Settings = %+v, want %+v", so.Settings, want)
	}
}

func TestSplitStoreOptions_AcceptsOptionsWithoutSetting(t *testing.T) {
	newEntity := func(_ context.Context, _ *adapterStore, mod func(*adapterEntity)) (adapterEntity, error) {
		var e adapterEntity
		mod(&e)
		return e, nil
	}
	write := func(context.Context, *adapterStore, *adapterEntity) error { return nil }
	so, err := ext.SplitStoreOptions[*adapterStore, adapterOption]([]dokime.StoreOption{
		dokime.WithName("main"),
		dokime.WithFixture(newEntity),
		dokime.WithWriter(write),
		dokime.WithUpdate(write),
	}, ext.StoreSettings{})
	if err != nil {
		t.Fatalf("SplitStoreOptions: %v", err)
	}
	if len(so.Rest) != 4 || so.Settings != (ext.StoreSettings{}) {
		t.Errorf("Rest has %d options and Settings = %+v, want 4 options and no settings", len(so.Rest), so.Settings)
	}
}

func TestSplitStoreOptions_ReturnsErrorOfOption(t *testing.T) {
	_, err := ext.SplitStoreOptions[*adapterStore, adapterOption](
		[]dokime.StoreOption{dokime.WithDialect(dokime.StoreDialect{})},
		ext.StoreSettings{Dialect: true},
	)
	if err == nil || !strings.Contains(err.Error(), "Classify function of the dialect must not be nil") {
		t.Errorf("error = %v, want the error of WithDialect", err)
	}
}
