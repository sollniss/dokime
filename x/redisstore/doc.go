// Package redisstore adds a store for the go-redis client to dokime. The store
// records each command of the application as a statement, so a test can check
// the commands with [dokime.StoreHandle.Calls] and inject faults with
// [dokime.StoreHandle.On]. The patterns are the same as for a SQL store. The
// verb is the command. The targets are the keys.
//
// Redis has no transactions that the store can roll back. [WithFactory]
// opens a new client for each test, so give each test its own server or its own
// database. To keep the data of each sub-session separate, add
// [WithSubSessionSnapshots].
//
// A rule applies to 1 command, and to the EXEC of a transaction. A rule does
// not apply to the commands of a pipeline or to the commands in a
// transaction, but the store records them.
package redisstore
