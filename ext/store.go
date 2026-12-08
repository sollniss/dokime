package ext

import (
	"fmt"
	"reflect"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/internal/engine"
)

// StoreSettings holds 1 value for each part of a store that a store adapter
// can build itself, for example the open function. Only 1 option of dokime
// can set such a part. As the argument of [SplitStoreOptions], a true field
// means that the adapter supports the options for that part. The adapter uses
// these options or rejects them itself.
//
// The options of dokime without such a part, for example [dokime.WithName]
// and [dokime.WithFixture], work on each store.
type StoreSettings struct {
	// Open is the open function of [dokime.WithOpen].
	Open bool
	// Fork is the fork function of [dokime.WithFork] and
	// [dokime.WithSnapshotFork].
	Fork bool
	// Dialect is the dialect of [dokime.WithDialect].
	Dialect bool
}

// field returns the field of s for the setting, or nil for a setting that no
// adapter can support.
func (s *StoreSettings) field(setting engine.StoreSetting) *bool {
	switch setting {
	case engine.SettingOpen:
		return &s.Open
	case engine.SettingFork:
		return &s.Fork
	case engine.SettingDialect:
		return &s.Dialect
	case engine.SettingName, engine.SettingRecorder:
	}
	return nil
}

// StoreOptions is the result of [SplitStoreOptions]: the options of a store
// adapter and the options of dokime, and what the options of dokime set.
type StoreOptions[O any] struct {
	// Own holds the options of the adapter, in the order of the caller.
	Own []O
	// Rest holds the other options, in the order of the caller. The adapter
	// gives them to [dokime.WithStore].
	Rest []dokime.StoreOption
	// Name is the name from [dokime.WithName], or "".
	Name string
	// Dialect is the dialect from [dokime.WithDialect]. It is valid only if
	// Settings.Dialect is true.
	Dialect dokime.StoreDialect
	// Settings reports the parts of the store that the options of dokime set.
	Settings StoreSettings
}

// SplitStoreOptions separates the options of a store adapter from the options
// of dokime. O is the option type of the adapter. S is the type of the
// store. known holds the parts of the store that the adapter supports. If an
// option of dokime sets another part, SplitStoreOptions returns an error. So
// the adapter rejects each option that it does not know.
//
// The ApplyStore method of O must return an error, because [dokime.WithStore]
// calls it only for an option that the caller gave to another store. If an
// option of dokime returns an error, SplitStoreOptions returns that error.
func SplitStoreOptions[S any, O dokime.StoreOption](
	opts []dokime.StoreOption, known StoreSettings,
) (StoreOptions[O], error) {
	so := StoreOptions[O]{Rest: make([]dokime.StoreOption, 0, len(opts))}
	for _, opt := range opts {
		if o, ok := opt.(O); ok {
			so.Own = append(so.Own, o)
			continue
		}
		// Each option gets its own configuration, so 2 options that set the
		// same value fail in dokime.WithStore, not here.
		sc := dokime.NewStoreConfig[S]()
		if err := opt.ApplyStore(sc); err != nil {
			return StoreOptions[O]{}, err
		}
		for setting, option := range engine.StoreSettingsOf(sc) {
			if setting == engine.SettingName {
				continue
			}
			if supported := known.field(setting); supported == nil || !*supported {
				return StoreOptions[O]{}, fmt.Errorf(
					"dokime.%s is not supported: a store of type %s does not accept an option for its %s",
					option, reflect.TypeFor[S](), setting,
				)
			}
			*so.Settings.field(setting) = true
		}
		if n := sc.Name(); n != "" {
			so.Name = n
		}
		if d, ok := sc.Dialect(); ok {
			so.Dialect = d
		}
		so.Rest = append(so.Rest, opt)
	}
	return so, nil
}
