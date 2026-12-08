package statement

import (
	"slices"
	"sync"
	"sync/atomic"

	"github.com/sollniss/dokime/internal/sqlclass"
	"github.com/sollniss/dokime/statement/sqlscan"
)

// Kind is the kind of a [Statement]. The kinds are the same for
// every store, so a pattern with a kind works for each store.
type Kind string

// The kinds of statements.
const (
	// Read reads data: SELECT in SQL, GET in Redis.
	Read Kind = "read"
	// Write changes data: INSERT, UPDATE, DELETE, and MERGE in SQL.
	Write Kind = "write"
	// Tx starts or ends a transaction of the application: BEGIN,
	// COMMIT, and ROLLBACK.
	Tx Kind = "tx"
	// DDL changes the schema, for example CREATE TABLE or ALTER TABLE.
	DDL Kind = "ddl"
	// Other is every other statement, for example SET.
	Other Kind = "other"
)

// Input is 1 operation of the application on a store, as the application sent
// it. The dialect of a store adapter creates a [Statement] from it.
type Input struct {
	// Text is the operation as text, for example a SQL text or a Redis
	// command.
	Text string
	// Args are the parts of an operation that the store gets as a list, for
	// example the name and the arguments of a Redis command. Then a dialect
	// does not split Text. Args is nil if the adapter has only the text.
	Args []string
}

// Statement is 1 operation of the application on a store, in terms that all
// stores share. The dialect of a store adapter creates it, for example with
// [SQLDialect.Classify] for SQL. A Statement is read-only: values can share
// the Targets slice, so do not change the elements of Targets.
type Statement struct {
	// Verb is the operation in the terms of the store, in upper case. For
	// SQL, it is the first keyword of the main statement, for example
	// "SELECT" or "INSERT".
	Verb string
	// Kind is the kind of the operation.
	Kind Kind
	// Targets are the names that the operation uses: tables for SQL, keys for
	// Redis. The first target is the main target.
	Targets []string
	// Text is the operation as the application sent it, for failure
	// messages.
	Text string
	// TxEffect is the effect of the operation on the transaction of the
	// application. For a text with 2 or more statements, it is the effect of
	// the first statement.
	TxEffect TxEffect
	// TxChain is true for these statements, which start the next transaction:
	//
	//   - COMMIT AND CHAIN
	//   - ROLLBACK AND CHAIN
	TxChain bool
}

// SQLDialect classifies the SQL of a database. This package has these
// dialects:
//
//   - [Postgres]
//   - [MySQL]
//   - [SQLite]
//   - [GenericSQL]
//
// A store adapter for another database can create its own SQLDialect. Do not
// copy a SQLDialect after its first use, because it holds a cache.
type SQLDialect struct {
	// Name is the name of the dialect, for messages.
	Name string
	// Syntax holds the rules of the dialect for the tokens.
	Syntax sqlscan.Syntax
	// ImplicitCommit reports whether the database commits the open
	// transaction before the statement runs, as MySQL does for CREATE TABLE.
	// The function reads the first words of the statement from the
	// [SQLHead]. If ImplicitCommit is nil, no statement commits implicitly.
	ImplicitCommit func(h *SQLHead) bool
	// AbortStatement is a statement that fails and aborts the open
	// transaction, as a real error does on the database. It is "" for a
	// database whose transaction stays usable after an error.
	AbortStatement string

	cache sqlCache
}

// The SQL dialects of this package.
//
//nolint:gochecknoglobals // Each dialect has the cache of its results.
var (
	// Postgres is the dialect of PostgreSQL. Its abort statement divides by
	// zero. Postgres then rejects the later statements of the transaction.
	Postgres = &SQLDialect{Name: "postgres", Syntax: sqlscan.Postgres, AbortStatement: "SELECT 1/0"}
	MySQL    = &SQLDialect{Name: "mysql", Syntax: sqlscan.MySQL, ImplicitCommit: mysqlImplicitCommit}
	SQLite   = &SQLDialect{Name: "sqlite", Syntax: sqlscan.SQLite}
	// GenericSQL is the dialect for a database without its own dialect. It
	// accepts the quoted names of all dialects and the literals of Postgres.
	GenericSQL = &SQLDialect{Name: "sql", Syntax: sqlscan.Generic}
)

// Classify creates the [Statement] of the SQL text of in. It reads the tokens
// of the text and does not parse it. Classify finds the tables after these
// words:
//
//   - FROM
//   - JOIN
//   - INTO
//   - USING
//   - TABLE
//   - the verb of an UPDATE
//
// Classify does not see the tables that a function, a view, or dynamic SQL
// uses. An unquoted name is in lower case, as in Postgres. The calls for the
// same text share 1 Targets slice.
func (d *SQLDialect) Classify(in Input) Statement {
	text := in.Text
	if e, ok := d.cache.load(text); ok {
		st := e.st
		st.Text = text
		return st
	}
	r := sqlclass.Classify(text, d.Syntax)
	ctl := d.txControl(text, sqlscan.FirstWord(text, d.Syntax))
	// slices.Clip sets the capacity of Targets to its length. An append to
	// Targets then copies the slice and does not change the cache.
	st := Statement{
		Verb: r.Verb, Kind: Kind(r.Kind), Targets: slices.Clip(r.Targets), Text: text,
		TxEffect: ctl.Effect, TxChain: ctl.Chain,
	}
	if len(text) <= maxCachedSQLText && d.cache.count.Load() < maxCachedSQL {
		cached := sqlCacheEntry{st: st, ctl: ctl}
		cached.st.Text = ""
		if _, loaded := d.cache.m.LoadOrStore(text, cached); !loaded {
			d.cache.count.Add(1)
		}
	}
	return st
}

// The limits of the cache of a dialect. An application that puts values into
// its statement texts sends a new text for each statement. The limits keep the
// memory of the cache small for such an application.
const (
	maxCachedSQL     = 4096
	maxCachedSQLText = 4096
)

// sqlCache is a cache of classified texts. [SQLDialect.Classify] adds the
// texts. [SQLDialect.TxControl] also reads them.
type sqlCache struct {
	m     sync.Map // text string -> sqlCacheEntry
	count atomic.Int64
}

// sqlCacheEntry is the result for 1 text. The cached Statement has no text.
// The results for the text share the Targets slice of the entry.
type sqlCacheEntry struct {
	st  Statement
	ctl TxControl
}

func (c *sqlCache) load(text string) (sqlCacheEntry, bool) {
	v, ok := c.m.Load(text)
	if !ok {
		return sqlCacheEntry{}, false
	}
	return v.(sqlCacheEntry), true //nolint:errcheck,forcetypeassert // The cache holds only sqlCacheEntry values.
}
