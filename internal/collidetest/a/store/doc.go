// Package store is only for tests. Its type T and the type T of
// internal/collidetest/b/store have the same reflect.Type.String(), "store.T".
// Tests use the 2 types for the sort rule of computeStoreOrder that compares
// package paths.
package store
