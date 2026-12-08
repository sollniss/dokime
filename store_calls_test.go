package dokime_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/sqlstore"
	"github.com/sollniss/dokime/statement"
)

// recDriver is a SQL driver that appends each statement to a shared log, also
// the statements that start, commit, and roll back a transaction. As in
// Postgres, the statement of [abortingDialect] aborts the
// transaction: the driver then rejects each statement until a ROLLBACK. The
// tests of the transactions and savepoints of package sqlstore are in
// sqlstore/.
type (
	recDriver struct {
		log     *[]string
		mu      *sync.Mutex
		aborted *bool
	}
	recConn struct {
		log     *[]string
		mu      *sync.Mutex
		aborted *bool
	}
	recTx struct {
		log     *[]string
		mu      *sync.Mutex
		aborted *bool
	}
	recStmt struct {
		query   string
		log     *[]string
		mu      *sync.Mutex
		aborted *bool
	}
	recResult struct{}
	recRows   struct{}
)

func (d recDriver) Open(string) (driver.Conn, error) { return recConn(d), nil }

func (c recConn) Prepare(q string) (driver.Stmt, error) {
	return recStmt{q, c.log, c.mu, c.aborted}, nil
}
func (c recConn) Close() error { return nil }
func (c recConn) Begin() (driver.Tx, error) {
	c.rec("BEGIN")
	return recTx(c), nil
}
func (c recConn) rec(s string) {
	c.mu.Lock()
	*c.log = append(*c.log, s)
	c.mu.Unlock()
}

func (tx recTx) Commit() error   { tx.rec("COMMIT"); return nil }
func (tx recTx) Rollback() error { tx.rec("ROLLBACK"); return nil }
func (tx recTx) rec(s string) {
	tx.mu.Lock()
	*tx.log = append(*tx.log, s)
	tx.mu.Unlock()
}

func (s recStmt) Close() error  { return nil }
func (s recStmt) NumInput() int { return -1 }

func (s recStmt) Exec([]driver.Value) (driver.Result, error) {
	if err := s.run(); err != nil {
		return nil, err
	}
	return recResult{}, nil
}

func (s recStmt) Query([]driver.Value) (driver.Rows, error) {
	if err := s.run(); err != nil {
		return nil, err
	}
	return recRows{}, nil
}

// run logs the statement and returns its error. The driver logs no
// statement that it rejects.
func (s recStmt) run() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case *s.aborted && !strings.HasPrefix(s.query, "ROLLBACK"):
		return errAbortedTx
	case s.query == abortSQL:
		*s.aborted = true
		*s.log = append(*s.log, s.query)
		return errors.New("division by zero")
	case strings.HasPrefix(s.query, "ROLLBACK"):
		*s.aborted = false
	}
	*s.log = append(*s.log, s.query)
	return nil
}

func (recRows) Columns() []string              { return []string{"n"} }
func (recRows) Close() error                   { return nil }
func (recRows) Next([]driver.Value) error      { return io.EOF }
func (recResult) LastInsertId() (int64, error) { return 1, nil }
func (recResult) RowsAffected() (int64, error) { return 1, nil }

var (
	recDrvMu  sync.Mutex //nolint:gochecknoglobals // Only 1 goroutine at a time can use recDrvSeq.
	recDrvSeq int        //nolint:gochecknoglobals // This number gives each driver a unique name.
)

func openRecordingDB(t *testing.T) (db *sql.DB, log *[]string) {
	t.Helper()
	recDrvMu.Lock()
	recDrvSeq++
	name := fmt.Sprintf("recdrv-%d", recDrvSeq)
	recDrvMu.Unlock()

	log = &[]string{}
	mu := &sync.Mutex{}
	sql.Register(name, recDriver{log, mu, new(bool)})
	db, err := sql.Open(name, "")
	if err != nil {
		t.Fatal(err)
	}
	return db, log
}

type tapUser struct{ ID int }

func insertTapUser(ctx context.Context, db *sql.DB, modFn func(*tapUser)) (tapUser, error) {
	u := tapUser{ID: 1}
	modFn(&u)
	_, err := db.ExecContext(ctx, "INSERT INTO users (id) VALUES (?)", u.ID)
	return u, err
}

// tapEnv creates an environment with a SQL store on [recDriver].
func tapEnv(t *testing.T, routes func(db *sql.DB, mux *http.ServeMux), opts ...dokime.StoreOption) (
	*httpenv.Environment, *[]string,
) {
	t.Helper()
	db, log := openRecordingDB(t)
	opts = append(opts, dokime.WithFixture(insertTapUser))
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			mux := http.NewServeMux()
			routes(sqlstore.DB(s), mux)
			return mux
		},
		sqlstore.WithDB(db, opts...),
	)
	if err != nil {
		t.Fatal(err)
	}
	return env, log
}

// signUpRoute adds a route that runs 1 SELECT and 1 INSERT on the users
// table.
func signUpRoute(db *sql.DB, mux *http.ServeMux) {
	mux.HandleFunc("POST /users", func(w http.ResponseWriter, r *http.Request) {
		queryAndClose(r.Context(), db, "SELECT id FROM users WHERE email = ?", "a@b")
		_, _ = db.ExecContext(r.Context(), "INSERT INTO users (email) VALUES (?)", "a@b")
		w.WriteHeader(http.StatusCreated)
	})
}

// countPrefix counts the statements in log that start with prefix.
func countPrefix(log []string, prefix string) int {
	n := 0
	for _, l := range log {
		if strings.HasPrefix(l, prefix) {
			n++
		}
	}
	return n
}

func countIn(log []string, stmt string) int {
	n := 0
	for _, l := range log {
		if l == stmt {
			n++
		}
	}
	return n
}

func TestStoreCalls_RecordsOnlyAppStatements(t *testing.T) {
	env, _ := tapEnv(t, signUpRoute)
	env.Run(t, func(s *httpenv.Session) {
		// dokime does not record the statements of the fixture and the
		// statements with a ContextWithoutStoreCalls context.
		s.Fixture[tapUser]()
		_, _ = sqlstore.DB(s).ExecContext(dokime.ContextWithoutStoreCalls(s.Context()), "DELETE FROM users")

		s.App.POST("/users").Expect().Status(http.StatusCreated)

		db := s.Store[*sql.DB]()
		db.Calls("*").Count(2)
		db.Calls("SELECT users").Count(1)
		db.Calls("INSERT users").Count(1)
	})
}

func TestStoreCalls_MatchesPattern(t *testing.T) {
	env, _ := tapEnv(t, signUpRoute)
	env.Run(t, func(s *httpenv.Session) {
		s.App.POST("/users").Expect().Status(http.StatusCreated)
		db := s.Store[*sql.DB]()

		for _, tc := range []struct {
			pattern string
			want    int
		}{
			{"*", 2},
			{"read *", 1},
			{"write users", 1},
			{"SELECT users", 1},
			{"insert USERS", 1},
			{"DELETE *", 0},
			{"read orders", 0},
		} {
			t.Run(tc.pattern, func(t *testing.T) {
				if got := db.Calls(tc.pattern).Len(); got != tc.want {
					t.Errorf("Calls(%q) has %d statements, want %d", tc.pattern, got, tc.want)
				}
			})
		}
	})
}

// argsRoute adds a route that runs 1 UPDATE for each of the ids 1 and 2.
func argsRoute(errs *[]error) func(db *sql.DB, mux *http.ServeMux) {
	return func(db *sql.DB, mux *http.ServeMux) {
		mux.HandleFunc("POST /reset", func(_ http.ResponseWriter, r *http.Request) {
			for _, id := range []int64{1, 2} {
				_, err := db.ExecContext(r.Context(), "UPDATE accounts SET n = 0 WHERE id = ?", id)
				*errs = append(*errs, err)
			}
		})
	}
}

// argIs selects the statements with the argument want.
func argIs(want int64) dokime.CallMatcher {
	return dokime.MatcherFunc(fmt.Sprintf("arg %d", want), func(c *dokime.Call) bool {
		sc, ok := dokime.ExchangeOf[*dokime.StoreCall](c)
		return ok && slices.Contains(sc.Args, any(want))
	})
}

func TestStoreHandle_CallsMatchingSelectsByArguments(t *testing.T) {
	var errs []error
	env, _ := tapEnv(t, argsRoute(&errs))
	env.Run(t, func(s *httpenv.Session) {
		s.App.POST("/reset").Expect().Status(http.StatusOK)

		db := s.Store[*sql.DB]()
		got := db.CallsMatching(argIs(2)).Count(1).First()
		if !slices.Equal(got.Args, []any{int64(2)}) {
			t.Errorf("the matching statement has the arguments %v, want [2]", got.Args)
		}
		db.CallsMatching(argIs(3)).None()
	})
}

func TestStoreHandle_OnMatchingFailsOnlySelectedStatements(t *testing.T) {
	var errs []error
	env, log := tapEnv(t, argsRoute(&errs))
	env.Run(t, func(s *httpenv.Session) {
		db := s.Store[*sql.DB]()
		db.OnMatching(argIs(2)).Fail(dokime.FaultConflict)
		s.App.POST("/reset").Expect().Status(http.StatusOK)

		var fe *dokime.StoreFaultError
		if len(errs) != 2 || errs[0] != nil || !errors.As(errs[1], &fe) || fe.Fault != dokime.FaultConflict {
			t.Fatalf("errors of the statements = %v, want only a conflict for the id 2", errs)
		}
	})
	// The driver ran only the statement without a rule.
	if n := countIn(*log, "UPDATE accounts SET n = 0 WHERE id = ?"); n != 1 {
		t.Errorf("the driver ran the UPDATE %d times, want 1", n)
	}
}

func TestStoreCalls_RecordsRowsTxAndArgs(t *testing.T) {
	env, _ := tapEnv(t, signUpRoute)
	env.Run(t, func(s *httpenv.Session) {
		s.App.POST("/users").Expect().Status(http.StatusCreated)

		ins := s.Store[*sql.DB]().Calls("INSERT users").Last()
		if ins.Rows != 1 || ins.Tx != 0 || !slices.Equal(ins.Args, []any{"a@b"}) {
			t.Errorf("INSERT call = %+v", ins)
		}
	})
}

// transferRoute adds a route that runs 2 UPDATE statements in a transaction
// and 1 INSERT after the commit.
func transferRoute(db *sql.DB, mux *http.ServeMux) {
	mux.HandleFunc("POST /transfer", func(w http.ResponseWriter, r *http.Request) {
		tx, err := db.BeginTx(r.Context(), nil)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_, _ = tx.ExecContext(r.Context(), "UPDATE accounts SET n = n - 1 WHERE id = 1")
		_, _ = tx.ExecContext(r.Context(), "UPDATE accounts SET n = n + 1 WHERE id = 2")
		_ = tx.Commit()
		_, _ = db.ExecContext(r.Context(), "INSERT INTO audit (what) VALUES ('transfer')")
	})
}

func TestStoreCalls_RecordsAppTransactions(t *testing.T) {
	env, _ := tapEnv(t, transferRoute)
	env.Run(t, func(s *httpenv.Session) {
		resp := s.App.POST("/transfer").Expect().Status(http.StatusOK)
		db := s.Store[*sql.DB]()
		db.Calls("UPDATE accounts").Count(2).SameTx()
		db.Calls("tx").Count(2)
		db.SpanCalls(resp.Span(), "COMMIT").Count(1)
		// Recorded of a span lists only outbound calls, not store statements.
		if n := len(slices.Collect(resp.Span().Recorded())); n != 0 {
			t.Errorf("Span().Recorded() has %d calls, want 0", n)
		}
		if tx := db.Calls("COMMIT").Last().Tx; tx == 0 || tx != db.Calls("BEGIN").Last().Tx {
			t.Errorf("COMMIT has tx %d, BEGIN has tx %d", tx, db.Calls("BEGIN").Last().Tx)
		}
		if db.Calls("INSERT audit").Last().Tx != 0 {
			t.Error("the INSERT after the commit belongs to a transaction")
		}
	})
}

func TestStoreCalls_SameTxFailsOutsideTransaction(t *testing.T) {
	env, _ := tapEnv(t, transferRoute)
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env.Run(t, func(s *httpenv.Session) {
			s.App.POST("/transfer").Expect().Status(http.StatusOK)
			// The INSERT runs after the commit, outside the transaction.
			s.Store[*sql.DB]().Calls("write *").SameTx()
		})
	})
	if !failed {
		t.Fatalf("SameTx passed for an INSERT outside the transaction:\n%s", out)
	}
	if !strings.Contains(out, "INSERT INTO audit") {
		t.Errorf("the failure does not name the INSERT outside the transaction:\n%s", out)
	}
}

func TestStoreCallSet_AllGivesEachStatementWithIndex(t *testing.T) {
	db, _ := openRecordingDB(t)
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		for range 3 {
			if _, err := sqlstore.DB(s).ExecContext(s.Context(), "INSERT INTO items VALUES (1)"); err != nil {
				t.Fatal(err)
			}
		}
		inserts := s.Store[*sql.DB]().Calls("INSERT items").Count(3)

		var indexes []int
		for i, call := range inserts.All() {
			if call != inserts.At(i) {
				t.Errorf("All gives %+v at index %d, At gives %+v", call, i, inserts.At(i))
			}
			indexes = append(indexes, i)
		}
		if !slices.Equal(indexes, []int{0, 1, 2}) {
			t.Errorf("indexes = %v, want [0 1 2]", indexes)
		}
	}, sqlstore.WithDB(db))
}

func TestStoreRule_FailStopsStatementBeforeDriver(t *testing.T) {
	var errs []error
	env, log := tapEnv(t, func(db *sql.DB, mux *http.ServeMux) {
		mux.HandleFunc("POST /pay", func(_ http.ResponseWriter, r *http.Request) {
			// The handler retries a conflict, as an application must.
			for range 3 {
				_, err := db.ExecContext(r.Context(), "UPDATE accounts SET n = 0")
				errs = append(errs, err)
				if err == nil {
					return
				}
			}
		})
	})
	env.Run(t, func(s *httpenv.Session) {
		db := s.Store[*sql.DB]()
		db.On("UPDATE accounts").Times(2).Fail(dokime.FaultConflict)
		s.App.POST("/pay").Expect().Status(http.StatusOK)

		if len(errs) != 3 || errs[2] != nil {
			t.Fatalf("errors of the attempts = %v", errs)
		}
		var fe *dokime.StoreFaultError
		if !errors.As(errs[0], &fe) || fe.Fault != dokime.FaultConflict || fe.Statement.Verb != "UPDATE" {
			t.Errorf("first error = %v, want a conflict fault on the UPDATE", errs[0])
		}
		calls := db.Calls("UPDATE accounts").Count(3)
		first, third := calls.At(0), calls.At(2)
		if !first.Injected || first.Fault != dokime.FaultConflict || third.Injected {
			t.Errorf("first call = %+v, third call = %+v", first, third)
		}
		if err := db.Calls("UPDATE accounts").Calls().Err(0); !errors.Is(err, errs[0]) {
			t.Errorf("Err(0) = %v", err)
		}
	})
	// The driver ran only the attempt without a fault.
	if n := countIn(*log, "UPDATE accounts SET n = 0"); n != 1 {
		t.Errorf("the driver ran the UPDATE %d times, want 1", n)
	}
}

func TestStoreRule_AfterEffectFailsAfterStatementRuns(t *testing.T) {
	var gotErr error
	env, log := tapEnv(t, func(db *sql.DB, mux *http.ServeMux) {
		mux.HandleFunc("POST /orders", func(_ http.ResponseWriter, r *http.Request) {
			_, gotErr = db.ExecContext(r.Context(), "INSERT INTO orders (id) VALUES (1)")
		})
	})
	env.Run(t, func(s *httpenv.Session) {
		s.Store[*sql.DB]().On("INSERT orders").AfterEffect().Fail(dokime.FaultConnLost)
		s.App.POST("/orders").Expect().Status(http.StatusOK)
		if !errors.Is(gotErr, io.ErrUnexpectedEOF) {
			t.Errorf("error = %v, want io.ErrUnexpectedEOF", gotErr)
		}
		if c := s.Store[*sql.DB]().Calls("INSERT orders").Last(); c.Rows != 1 || !c.Injected {
			t.Errorf("call = %+v, want the rows of the statement that ran", c)
		}
	})
	if n := countIn(*log, "INSERT INTO orders (id) VALUES (1)"); n != 1 {
		t.Errorf("the driver ran the INSERT %d times, want 1", n)
	}
}

func TestStoreRule_NewerRuleAppliesFirst(t *testing.T) {
	errOld := errors.New("old rule")
	errNew := errors.New("new rule")
	env, _ := tapEnv(t, func(*sql.DB, *http.ServeMux) {})
	env.Run(t, func(s *httpenv.Session) {
		db := s.Store[*sql.DB]()
		db.On("write users").ReturnError(errOld)
		db.On("INSERT public.users").Times(1).ReturnError(errNew)

		var errs []error
		for range 2 {
			_, err := sqlstore.DB(s).ExecContext(s.Context(), "INSERT INTO public.users (email) VALUES ('a')")
			errs = append(errs, err)
		}
		// The newer rule applies to the first statement. After its 1 time,
		// the older rule applies.
		if !errors.Is(errs[0], errNew) || !errors.Is(errs[1], errOld) {
			t.Errorf("errors = %v, want [%v %v]", errs, errNew, errOld)
		}
	})
}

func TestStoreRule_SkipAndTimesSelectAttempts(t *testing.T) {
	errOwn := errors.New("own error")
	for _, tc := range []struct {
		name   string
		action func(r *dokime.StoreRule)
		check  func(err error) bool
	}{
		{
			name:   "ReturnError",
			action: func(r *dokime.StoreRule) { r.ReturnError(errOwn) },
			check:  func(err error) bool { return errors.Is(err, errOwn) },
		},
		{
			name:   "FailDuplicate",
			action: func(r *dokime.StoreRule) { r.FailDuplicate("users_email_key") },
			check: func(err error) bool {
				var fe *dokime.StoreFaultError
				return errors.As(err, &fe) && fe.Fault == dokime.FaultDuplicate && fe.Constraint == "users_email_key"
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, _ := tapEnv(t, func(*sql.DB, *http.ServeMux) {})
			env.Run(t, func(s *httpenv.Session) {
				tc.action(s.Store[*sql.DB]().On("INSERT users").Skip(1).Times(1))

				var errs []error
				for range 3 {
					_, err := sqlstore.DB(s).ExecContext(s.Context(), "INSERT INTO users (email) VALUES ('a')")
					errs = append(errs, err)
				}
				if errs[0] != nil || !tc.check(errs[1]) || errs[2] != nil {
					t.Errorf("errors = %v, want the action only on attempt 2", errs)
				}
			})
		})
	}
}

func TestStoreRule_FailedCommitRollsBack(t *testing.T) {
	var commitErr error
	env, log := tapEnv(t, func(db *sql.DB, mux *http.ServeMux) {
		mux.HandleFunc("POST /x", func(_ http.ResponseWriter, r *http.Request) {
			tx, _ := db.BeginTx(r.Context(), nil)
			_, _ = tx.ExecContext(r.Context(), "UPDATE t SET a = 1")
			commitErr = tx.Commit()
		})
	})
	env.Run(t, func(s *httpenv.Session) {
		s.Store[*sql.DB]().On("COMMIT").Fail(dokime.FaultConflict)
		s.App.POST("/x").Expect().Status(http.StatusOK)
	})
	if commitErr == nil {
		t.Fatal("commit returned nil")
	}
	if !rolledBack(*log, "tx_1") {
		t.Errorf("the failed commit did not roll back: %v", *log)
	}
}

// rolledBack reports whether the log rolls back to the savepoint before any
// release of it. The release after the rollback only ends the savepoint.
func rolledBack(log []string, savepoint string) bool {
	rb := slices.Index(log, "ROLLBACK TO SAVEPOINT "+savepoint)
	rel := slices.Index(log, "RELEASE SAVEPOINT "+savepoint)
	return rb >= 0 && (rel < 0 || rel > rb)
}

// abortingDialect returns a dialect that aborts a transaction after an error,
// as Postgres does.
func abortingDialect() dokime.StoreDialect {
	return dokime.StoreDialect{
		Classify:       statement.GenericSQL.Classify,
		AbortStatement: func() string { return abortSQL },
	}
}

// abortSQL is the abort statement of [abortingDialect].
const abortSQL = "SELECT 1/0"

var errAbortedTx = errors.New("current transaction is aborted")

func TestWithDialect_FaultAbortsTransactionOnDatabase(t *testing.T) {
	// After an injected fault, dokime aborts the transaction on the database.
	// The database then rejects the later statements itself. Their calls
	// have the error of the database, not a fault.
	var errs []error
	env, log := tapEnv(t, func(db *sql.DB, mux *http.ServeMux) {
		mux.HandleFunc("POST /x", func(_ http.ResponseWriter, r *http.Request) {
			tx, _ := db.BeginTx(r.Context(), nil)
			_, err1 := tx.ExecContext(r.Context(), "UPDATE t SET a = 1")
			_, err2 := tx.ExecContext(r.Context(), "UPDATE u SET b = 2")
			err3 := tx.Commit()
			// The next transaction works again.
			tx2, _ := db.BeginTx(r.Context(), nil)
			_, err4 := tx2.ExecContext(r.Context(), "UPDATE u SET b = 3")
			err5 := tx2.Commit()
			errs = []error{err1, err2, err3, err4, err5}
		})
	}, dokime.WithDialect(abortingDialect()))
	env.Run(t, func(s *httpenv.Session) {
		db := s.Store[*sql.DB]()
		db.On("UPDATE t").Fail(dokime.FaultDeadlock)
		s.App.POST("/x").Expect().Status(http.StatusOK)
		db.Calls("UPDATE u").Count(2)
		if c := db.Calls("UPDATE u").At(0); c.Fault != "" || c.Injected {
			t.Errorf("the UPDATE in the aborted transaction: fault %q, injected %v, want the error of the database",
				c.Fault, c.Injected)
		}
	})
	if len(errs) != 5 || errs[0] == nil || !errors.Is(errs[1], errAbortedTx) || !errors.Is(errs[2], errAbortedTx) ||
		errs[3] != nil || errs[4] != nil {
		t.Errorf("errors = %v", errs)
	}
	if !slices.Contains(*log, abortSQL) || slices.Contains(*log, "UPDATE u SET b = 2") || !rolledBack(*log, "tx_1") {
		t.Errorf("the transaction must abort on the database: %v", *log)
	}
	if !slices.Contains(*log, "RELEASE SAVEPOINT tx_2") {
		t.Errorf("the second transaction did not commit: %v", *log)
	}
}

// badConnDialect returns a dialect that returns [driver.ErrBadConn] for a
// lost connection.
func badConnDialect() dokime.StoreDialect {
	d := abortingDialect()
	d.FaultError = func(fc dokime.FaultContext) error {
		if fc.Fault == dokime.FaultConnLost {
			return fmt.Errorf("conn: %w", driver.ErrBadConn)
		}
		return nil
	}
	return d
}

func TestWithDialect_ErrBadConnIsError(t *testing.T) {
	db, _ := openRecordingDB(t)
	_, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NotFoundHandler() },
		sqlstore.WithDB(db, dokime.WithDialect(badConnDialect())),
	)
	if err == nil || !strings.Contains(err.Error(), "driver.ErrBadConn for conn-lost") {
		t.Errorf("err = %v, want an error about driver.ErrBadConn", err)
	}
}

func TestStoreRule_DelayUsesFakeClockAndContext(t *testing.T) {
	env, log := tapEnv(t, func(*sql.DB, *http.ServeMux) {})
	env.RunInBubble(t, func(s *httpenv.Session) {
		db := s.Store[*sql.DB]()
		db.On("SELECT slow").Delay(time.Hour)
		start := time.Now()
		if _, err := sqlstore.DB(s).ExecContext(s.Context(), "SELECT n FROM slow"); err != nil {
			t.Fatal(err)
		}
		if d := time.Since(start); d != time.Hour {
			t.Errorf("the statement took %s, want 1h", d)
		}

		ctx, cancel := context.WithTimeout(s.Context(), time.Minute)
		defer cancel()
		_, err := sqlstore.DB(s).ExecContext(ctx, "SELECT 1 FROM slow WHERE timeout")
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("error = %v, want context.DeadlineExceeded", err)
		}
	})
	if slices.Contains(*log, "SELECT 1 FROM slow WHERE timeout") {
		t.Error("the statement ran after the end of its context")
	}
}

func TestStoreRule_EndsWithSubTest(t *testing.T) {
	env, _ := tapEnv(t, func(*sql.DB, *http.ServeMux) {})
	env.Run(t, func(s *httpenv.Session) {
		s.Run("sub", func(t *testing.T, s *httpenv.Session) {
			s.Store[*sql.DB]().On("*").Fail(dokime.FaultReadOnly)
			if _, err := sqlstore.DB(s).ExecContext(s.Context(), "INSERT INTO t VALUES (1)"); err == nil {
				t.Error("the rule of the sub-test did not apply")
			}
			s.Store[*sql.DB]().Calls("*").Count(1)
		})
		if _, err := sqlstore.DB(s).ExecContext(s.Context(), "INSERT INTO t VALUES (2)"); err != nil {
			t.Errorf("the rule of the sub-test applied after its end: %v", err)
		}
		// The parent sees the statements of the sub-test.
		s.Store[*sql.DB]().Calls("INSERT t").Count(2)
	})
}

func TestStoreRule_WithoutActionFailsStatement(t *testing.T) {
	env, _ := tapEnv(t, func(*sql.DB, *http.ServeMux) {})
	env.Run(t, func(s *httpenv.Session) {
		s.Store[*sql.DB]().On("SELECT")
		_, err := sqlstore.DB(s).ExecContext(s.Context(), "SELECT 1")
		if err == nil || !strings.Contains(err.Error(), "has no action") {
			t.Errorf("error = %v", err)
		}
	})
}

func TestStoreRule_OnMatchingWithoutActionFailsStatement(t *testing.T) {
	env, _ := tapEnv(t, func(*sql.DB, *http.ServeMux) {})
	env.Run(t, func(s *httpenv.Session) {
		all := dokime.MatcherFunc("all", func(*dokime.Call) bool { return true })
		s.Store[*sql.DB]().OnMatching(all)
		_, err := sqlstore.DB(s).ExecContext(s.Context(), "SELECT 1")
		if err == nil || !strings.Contains(err.Error(), `"all" has no action`) {
			t.Errorf("error = %v", err)
		}
	})
}

func TestStoreCalls_FailureListsOnlyStatements(t *testing.T) {
	env, _ := tapEnv(t, func(db *sql.DB, mux *http.ServeMux) {
		mux.HandleFunc("GET /orders", func(_ http.ResponseWriter, r *http.Request) {
			for i := range 3 {
				queryAndClose(r.Context(), db, "SELECT id FROM items WHERE order_id = ?", i)
			}
		})
	})
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env.Run(t, func(s *httpenv.Session) {
			resp := s.App.GET("/orders").Expect()
			s.Store[*sql.DB]().SpanCalls(resp.Span(), "read items").AtMost(1)
		})
	})
	if !failed {
		t.Fatal("AtMost(1) passed for 3 statements")
	}
	for _, want := range []string{
		"expected at most 1 matching statement(s), got 3",
		"recorded statements:",
		"SELECT id FROM items WHERE order_id = ? [rows 0]",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output does not contain %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "outbound") || strings.Contains(out, "hint:") {
		t.Errorf("output mentions outbound calls or has a hint:\n%s", out)
	}
}

func TestStoreSpanCalls_HintNamesStatementsWithoutSpan(t *testing.T) {
	env, _ := tapEnv(t, func(db *sql.DB, mux *http.ServeMux) {
		mux.HandleFunc("GET /orders", func(http.ResponseWriter, *http.Request) {
			// The application does not give the context of the request to the
			// database, so the statements have no span.
			for i := range 2 {
				queryAndClose(
					context.Background(), //nolint:usetesting // The application drops the request context.
					db, "SELECT id FROM items WHERE order_id = ?", i,
				)
			}
		})
	})
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env.Run(t, func(s *httpenv.Session) {
			resp := s.App.GET("/orders").Expect()
			s.Store[*sql.DB]().SpanCalls(resp.Span(), "read items").Count(2)
		})
	})
	want := "hint: 2 matching statement(s) without a span ran during Request(GET /orders)."
	if !failed || !strings.Contains(out, want) {
		t.Errorf("failed = %v, want output with %q:\n%s", failed, want, out)
	}
}

func TestStoreSpanCalls_NoneFailsForStatementsWithoutSpan(t *testing.T) {
	env, _ := tapEnv(t, func(db *sql.DB, mux *http.ServeMux) {
		mux.HandleFunc("GET /orders", func(http.ResponseWriter, *http.Request) {
			queryAndClose(
				context.Background(), //nolint:usetesting // The application drops the request context.
				db, "SELECT id FROM items WHERE order_id = ?", 1,
			)
		})
	})
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env.Run(t, func(s *httpenv.Session) {
			resp := s.App.GET("/orders").Expect()
			s.Store[*sql.DB]().SpanCalls(resp.Span(), "read items").None()
		})
	})
	want := "expected no matching statement, got 0, but 1 more matching statement(s) can belong to the set"
	if !failed || !strings.Contains(out, want) {
		t.Errorf("failed = %v, want output with %q:\n%s", failed, want, out)
	}
}

func TestStoreSpanCalls_StatementsWithSpanKeepOthersOut(t *testing.T) {
	env, _ := tapEnv(t, func(db *sql.DB, mux *http.ServeMux) {
		mux.HandleFunc("GET /orders", func(_ http.ResponseWriter, r *http.Request) {
			queryAndClose(r.Context(), db, "SELECT id FROM items WHERE order_id = ?", 1)
			// A detached statement on purpose, for example an audit log.
			queryAndClose(
				context.Background(), //nolint:usetesting // A detached statement on purpose.
				db, "SELECT id FROM items WHERE order_id = ?", 2,
			)
		})
	})
	env.Run(t, func(s *httpenv.Session) {
		resp := s.App.GET("/orders").Expect()
		s.Store[*sql.DB]().SpanCalls(resp.Span(), "read items").Count(1)
	})
}

func TestStoreHandle_CallsPanicsOnInvalidPattern(t *testing.T) {
	env, _ := tapEnv(t, func(*sql.DB, *http.ServeMux) {})
	for _, pattern := range []string{"", "SELECT users extra"} {
		t.Run(pattern, func(t *testing.T) {
			env.Run(t, func(s *httpenv.Session) {
				defer func() {
					if r := recover(); r == nil {
						t.Errorf("Calls(%q) did not panic", pattern)
					}
				}()
				s.Store[*sql.DB]().Calls(pattern)
			})
		})
	}
}

func TestStoreHandle_CallsPanicsWithoutStatements(t *testing.T) {
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
		dokime.WithStore(&struct{}{}),
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *httpenv.Session) {
		defer func() {
			if r, _ := recover().(string); !strings.Contains(r, "records no statements") {
				t.Errorf("recover() = %q, want a panic about a store without statements", r)
			}
		}()
		s.Store[*struct{}]().Calls("*")
	})
}

func TestStoreCalls_ConcurrentRequestsHaveOwnSpans(t *testing.T) {
	env, _ := tapEnv(t, func(db *sql.DB, mux *http.ServeMux) {
		mux.HandleFunc("GET /n/{n}", func(_ http.ResponseWriter, r *http.Request) {
			n := len(r.PathValue("n"))
			for range n {
				queryAndClose(r.Context(), db, "SELECT id FROM t")
			}
		})
	})
	env.Run(t, func(s *httpenv.Session) {
		db := s.Store[*sql.DB]()
		s.Concurrent(8, func(_ dokime.TestingT, s *httpenv.Session, i int) struct{} {
			path := "/n/" + strings.Repeat("x", i+1)
			resp := s.App.GET(path).Expect().Status(http.StatusOK)
			db.SpanCalls(resp.Span(), "SELECT t").Count(i + 1)
			return struct{}{}
		})
		db.Calls("SELECT t").Count(36)
	})
}

func queryAndClose(ctx context.Context, db *sql.DB, query string, args ...any) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return
	}
	defer rows.Close()
	_ = rows.Err()
}

func TestStoreRule_ScopedToSession(t *testing.T) {
	// A store rule of a sub-test applies only to the statements of that sub-test
	// and its nested sub-tests. A statement with the context of another session of
	// the tree does not see it. Here the other session is the parent.
	env, _ := tapEnv(t, func(*sql.DB, *http.ServeMux) {})
	env.Run(t, func(parent *httpenv.Session) {
		parent.Run("adds rule", func(t *testing.T, s *httpenv.Session) {
			s.Store[*sql.DB]().On("INSERT t").Fail(dokime.FaultReadOnly)
			if _, err := sqlstore.DB(s).ExecContext(parent.Context(), "INSERT INTO t VALUES (1)"); err != nil {
				t.Errorf("the rule of a sub-test applied to a statement of another session: %v", err)
			}
			if _, err := sqlstore.DB(s).ExecContext(s.Context(), "INSERT INTO t VALUES (2)"); err == nil {
				t.Error("the rule of the sub-test did not apply to its own statement")
			}
			s.Run("nested", func(t *testing.T, s *httpenv.Session) {
				if _, err := sqlstore.DB(s).ExecContext(s.Context(), "INSERT INTO t VALUES (3)"); err == nil {
					t.Error("the rule of the parent sub-test did not apply to its nested sub-test")
				}
			})
		})
	})
}

func TestConcurrent_RunInWorkerFailsBeforeFork(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  func(t *testing.T) (*httpenv.Environment, *[]string)
	}{
		{"without stores", func(t *testing.T) (*httpenv.Environment, *[]string) {
			env, err := httpenv.New(func(*testing.T, *dokime.FactoryContext) http.Handler { return nil })
			if err != nil {
				t.Fatal(err)
			}
			return env, &[]string{}
		}},
		{"with savepoint store", func(t *testing.T) (*httpenv.Environment, *[]string) {
			return tapEnv(t, func(*sql.DB, *http.ServeMux) {})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, log := tc.env(t)
			var bodyRan atomic.Bool
			var savepoints int
			failed, out := dokimetest.FailedOutput(func(t *testing.T) {
				env.Run(t, func(s *httpenv.Session) {
					savepoints = countPrefix(*log, "SAVEPOINT")
					s.Concurrent(2, func(_ dokime.TestingT, w *httpenv.Session, _ int) int {
						w.Run("sub", func(*testing.T, *httpenv.Session) { bodyRan.Store(true) })
						return 0
					})
					if n := countPrefix(*log, "SAVEPOINT"); n != savepoints {
						t.Errorf("the workers forked the stores: %d savepoint statements, want %d", n, savepoints)
					}
				})
			})
			if !failed || !strings.Contains(out, "in a Concurrent worker") {
				t.Errorf("Run in a worker must fail the test, output:\n%s", out)
			}
			if strings.Contains(out, "the workers forked the stores") {
				t.Errorf("Run in a worker forked the stores, output:\n%s", out)
			}
			if bodyRan.Load() {
				t.Error("the body of the sub-session ran in a worker")
			}
		})
	}
}
