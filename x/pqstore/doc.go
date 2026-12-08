// Package pqstore adds Postgres with the driver github.com/lib/pq to the SQL
// store of package sqlstore. Its dialect gives the application a *[pq.Error]
// with the SQLSTATE code of Postgres for the faults of a [dokime.StoreRule].
// So code such as a check for the code 23505 handles an injected fault as a
// real one.
//
// [WithDB] and [WithFactory] register the SQL store with the dialect. To use
// the dialect with options of package sqlstore, give [Dialect] to
// [dokime.WithDialect]. For pgx under database/sql, use the dialect of
// github.com/sollniss/dokime/x/pgxstore.
package pqstore
