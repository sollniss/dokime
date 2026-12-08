// Package statement describes the operations that an application sends to a
// store. Each operation has a verb, a [Kind], and targets. For SQL, the verb
// is SELECT or INSERT and the targets are tables. For Redis, the verb is the
// command and the targets are keys. The patterns, the assertions, and the
// fault rules of dokime use only these fields, so the same pattern, for
// example "write accounts", works for each store.
//
// A store adapter creates a [Statement] for each operation of the
// application. [SQLDialect.Classify] creates a [Statement] for SQL. The
// [TxEffect] of a [Statement] tells its effect on the transaction of the
// application, for SQL and for stores without SQL.
package statement
