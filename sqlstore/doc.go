// Package sqlstore registers a database/sql store. Each test gets its own
// *[sql.DB], which wraps 1 transaction of a real database. When the test ends,
// the store rolls back the transaction. Each sub-session gets a savepoint. A
// test without a session uses [Begin] and [Isolate] instead.
//
// The store records the statements of the application. A test checks them
// with the Calls method of the store and injects faults with its On method.
// The SQL store wraps the database itself, so it does not support
// [dokime.WithOpen] and [dokime.WithFork].
//
// # Transactions
//
// Each db.BeginTx of the application becomes a savepoint in the transaction of
// the test. So the application must not have 2 open transactions on the
// *[sql.DB] of a test. The second db.BeginTx then returns an error and fails
// the test, also if the application ignores the error. This check depends on
// the order of the goroutines. To test concurrent transactions, use a real
// database in a separate top-level test.
//
// Ping uses the transaction's own connection and the real driver's ping,
// if supported. The store adds no query or savepoint. A failed or canceled
// native ping can abort the test transaction or retire its connection. Use
// [WithCopies] for tests that deliberately break connections.
//
// Statements without a transaction can run concurrently. While another
// goroutine has an open transaction, such a statement runs inside that
// transaction. A rollback of the transaction then also undoes the statement.
//
// The store handles a BEGIN, COMMIT, or ROLLBACK in the SQL text as
// db.BeginTx, tx.Commit, and tx.Rollback on the same connection. A COMMIT or
// a ROLLBACK without an open transaction does nothing. The store fails the
// test for these statements:
//
//   - A BEGIN on a connection with an open transaction.
//   - A string with a transaction statement and another statement, for example
//     "COMMIT; INSERT ...".
//   - With the MySQL driver, a statement that commits the transaction in
//     MySQL, for example CREATE TABLE, TRUNCATE, or a SET of the variable
//     autocommit.
//
// In the transaction of a test, the database does not behave as in production
// in each case. The guide lists the differences. [WithCopies] gives each test
// its own database instead.
package sqlstore
