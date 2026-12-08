package sqlstore

import (
	"reflect"
	"testing"
)

func TestIsPostgresDriverPath_MatchesPostgresDrivers(t *testing.T) {
	for path, want := range map[string]bool{
		"github.com/jackc/pgx/v5/stdlib":  true,
		"github.com/jackc/pgx/v4/stdlib":  true,
		"github.com/lib/pq":               true,
		"github.com/go-sql-driver/mysql":  false,
		"modernc.org/sqlite":              false,
		"github.com/lib/pqx":              false,
		"github.com/jackc/pgxotel/stdlib": false,
	} {
		if got := inPackage(path, postgresDriverPaths); got != want {
			t.Errorf("inPackage(%q, postgresDriverPaths) = %v, want %v", path, got, want)
		}
	}
}

func TestInPackage_MatchesMySQLDriver(t *testing.T) {
	for path, want := range map[string]bool{
		"github.com/go-sql-driver/mysql":     true,
		"github.com/go-sql-driver/mysqlx":    false,
		"github.com/jackc/pgx/v5/stdlib":     false,
		"github.com/go-sql-driver/mysql/sub": true,
	} {
		if got := inPackage(path, mysqlDriverPaths); got != want {
			t.Errorf("inPackage(%q, mysqlDriverPaths) = %v, want %v", path, got, want)
		}
	}
}

type localDriver struct{}

func TestIsPostgresDriver_ChecksPackageOfType(t *testing.T) {
	if isPostgresDriver(reflect.TypeFor[*localDriver]()) {
		t.Error("a driver of this package is not a Postgres driver")
	}
	if isPostgresDriver(nil) {
		t.Error("a nil type is not a Postgres driver")
	}
}
