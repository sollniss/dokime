// Package mysqlstore adds MySQL to the SQL store of package sqlstore. Its
// dialect gives the application the errors of the MySQL driver
// github.com/go-sql-driver/mysql for the faults of a [dokime.StoreRule]. So
// code such as a check for error 1062 handles an injected fault as a real one.
//
// [WithDB] and [WithFactory] register the SQL store with the dialect. To use
// the dialect with options of package sqlstore, give [Dialect] to
// [dokime.WithDialect].
package mysqlstore
