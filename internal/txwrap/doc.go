// Package txwrap wraps a [sql.Tx] into a [sql.DB]. Each transaction that the
// code starts on the [sql.DB] is a savepoint in the wrapped transaction.
//
// txwrap uses many ideas from https://github.com/DATA-DOG/go-txdb.
package txwrap
