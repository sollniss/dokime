module github.com/sollniss/dokime/x/mysqlstore

go 1.27.0

replace github.com/sollniss/dokime => ../../

require (
	github.com/go-sql-driver/mysql v1.10.1
	github.com/sollniss/dokime v0.0.0-00010101000000-000000000000
)

require filippo.io/edwards25519 v1.2.0 // indirect
