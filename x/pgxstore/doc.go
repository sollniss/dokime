// Package pgxstore adds a store for pgx to dokime. The store is for an
// application that uses pgx without database/sql. The store gives the
// application a *[pgxpool.Pool], so the code of the application does not
// change. [Pool] returns the pool of the current session.
//
// [WithTemplate] gives each test its own copy of a template database, so
// transactions, locks, errors, and concurrent connections work as in
// production. [WithMigrator] creates the template from migrations. The store
// records statements and applies store rules.
//
// To run each test in 1 transaction, use the database/sql driver of pgx with
// the store of [github.com/sollniss/dokime/sqlstore]. Give [Dialect] to that
// store.
package pgxstore
