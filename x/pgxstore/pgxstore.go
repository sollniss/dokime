package pgxstore

import (
	"errors"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/ext"
)

// Pool returns the same value as this code:
//
//	s.Store[*pgxpool.Pool](name...).Ref
//
// Pool works with every [dokime.Session], also in a factory and in a hook. If
// the environment has no pgx store with this name, Pool panics.
func Pool(s dokime.Session, name ...string) *pgxpool.Pool {
	core := dokime.CoreOf(s)
	return core.Store[*pgxpool.Pool](name...).Ref
}

// option is an option of this package. [dokime.StoreConfig] has no field for
// these options, so splitOpts finds them by their type. If ApplyStore runs,
// the caller gave the option to another store.
type option struct {
	name string
	tmpl func(*templateConfig)
}

// ApplyStore implements [dokime.StoreOption].
func (o option) ApplyStore(*dokime.StoreConfig) error {
	return errors.New("pgxstore: " + o.name +
		": the option is for a pgx store; give it to WithTemplate or WithMigrator")
}

// splitOpts separates the options of this package from the options of dokime.
// It also returns the name of the store from [dokime.WithName]. The stores of
// this package have their own open function and fork function, so splitOpts
// rejects [dokime.WithOpen] and [dokime.WithFork].
func splitOpts(
	opts []dokime.StoreOption, openHint, forkHint string,
) ([]dokime.StoreOption, []option, string, error) {
	so, err := ext.SplitStoreOptions[*pgxpool.Pool, option](
		opts, ext.StoreSettings{Open: true, Fork: true, Dialect: true},
	)
	if err != nil {
		return nil, nil, "", err
	}
	if so.Settings.Open {
		return nil, nil, "", errors.New("pgxstore: WithOpen is not supported on a pgx store; " + openHint)
	}
	if so.Settings.Fork {
		return nil, nil, "", errors.New("pgxstore: WithFork is not supported on a pgx store; " + forkHint)
	}
	return so.Rest, so.Own, so.Name, nil
}
