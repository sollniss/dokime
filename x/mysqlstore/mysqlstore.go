package mysqlstore

import (
	"database/sql"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/sqlstore"
)

// WithDB registers the SQL store of [sqlstore.WithDB] with the MySQL
// [Dialect]. The options are the options of [sqlstore.WithDB]. A
// [dokime.WithDialect] option replaces the MySQL dialect.
func WithDB(db *sql.DB, opts ...dokime.StoreOption) dokime.EnvironmentOption {
	return sqlstore.WithDB(db, withDialect(opts)...)
}

// WithFactory registers the SQL store of [sqlstore.WithFactory] with the
// MySQL [Dialect]. The options are the options of [sqlstore.WithFactory].
func WithFactory(factory func(t *testing.T) *sql.DB, opts ...dokime.StoreOption) dokime.EnvironmentOption {
	return sqlstore.WithFactory(factory, withDialect(opts)...)
}

// withDialect adds the MySQL [Dialect] to the options. A [dokime.WithDialect]
// option of the caller replaces the MySQL dialect.
func withDialect(opts []dokime.StoreOption) []dokime.StoreOption {
	for _, opt := range opts {
		sc := dokime.NewStoreConfig[*sql.DB]()
		// An option with an error fails later, in sqlstore.
		if opt.ApplyStore(sc) != nil {
			continue
		}
		if _, ok := sc.Dialect(); ok {
			return opts
		}
	}
	return append([]dokime.StoreOption{dokime.WithDialect(Dialect())}, opts...)
}
