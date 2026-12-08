package redisstore_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/statement"
	"github.com/sollniss/dokime/x/redisstore"
)

func newClient(t *testing.T) *redis.Client {
	t.Helper()
	mr := miniredis.RunT(t)
	return redis.NewClient(&redis.Options{Addr: mr.Addr()})
}

// redisEnv creates an environment with a Redis store. The handler at POST /run
// calls fn with the client of the test and the context of the request. The
// handler stores the error that fn returns in *got.
func redisEnv(t *testing.T, fn func(context.Context, *redis.Client) error, got *error) *httpenv.Environment {
	t.Helper()
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			client := redisstore.Redis(s)
			mux := http.NewServeMux()
			mux.HandleFunc("POST /run", func(_ http.ResponseWriter, r *http.Request) {
				*got = fn(r.Context(), client)
			})
			return mux
		},
		redisstore.WithFactory(newClient, dokime.WithFixture(putSession)),
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

type session struct{ ID string }

func putSession(ctx context.Context, c *redis.Client, modFn func(*session)) (session, error) {
	s := session{ID: "s1"}
	modFn(&s)
	return s, c.Set(ctx, "session:"+s.ID, "alice", 0).Err()
}

func TestStoreCalls_RecordsCommands(t *testing.T) {
	var got error
	env := redisEnv(t, func(ctx context.Context, c *redis.Client) error {
		if err := c.Get(ctx, "session:s1").Err(); err != nil {
			return err
		}
		if err := c.Set(ctx, "session:s2", "bob", time.Hour).Err(); err != nil {
			return err
		}
		if err := c.MSet(ctx, "a", "1", "b", "2").Err(); err != nil {
			return err
		}
		return c.Del(ctx, "session:s1", "a").Err()
	}, &got)

	env.Run(t, func(s *httpenv.Session) {
		s.Fixture[session]()
		resp := s.App.POST("/run").Expect().Status(http.StatusOK)
		if got != nil {
			t.Fatal(got)
		}
		cache := s.Store[*redis.Client]()
		// dokime does not record the SET of the fixture.
		cache.Calls("*").Count(4)
		cache.Calls("read session:*").Count(1)
		cache.SpanCalls(resp.Span(), "write session:*").Count(2)
		cache.Calls("write b").Count(1)
		cache.Calls("DEL a").Count(1)
		if keys := cache.Calls("MSET").Last().Statement.Targets; !slices.Equal(keys, []string{"a", "b"}) {
			t.Errorf("keys of MSET = %q", keys)
		}
		if text := cache.Calls("SET").Last().Statement.Text; text != "set session:s2 bob ex 3600" {
			t.Errorf("text of SET = %q", text)
		}
	})
}

func TestStoreCalls_RecordsArgumentText(t *testing.T) {
	var got error
	env := redisEnv(t, func(ctx context.Context, c *redis.Client) error {
		// go-redis sends a []byte as its raw bytes, so the record shows the
		// same bytes.
		if err := c.Set(ctx, "blob", []byte("raw value"), 0).Err(); err != nil {
			return err
		}
		if err := c.Do(ctx, "get", []byte("blob")).Err(); err != nil {
			return err
		}
		return c.Do(ctx, "hset", "h", "a b", `q"t`, "n", 42, "f", 1.5, "e", "").Err()
	}, &got)

	env.Run(t, func(s *httpenv.Session) {
		s.App.POST("/run").Expect().Status(http.StatusOK)
		if got != nil {
			t.Fatal(got)
		}
		cache := s.Store[*redis.Client]()
		if text := cache.Calls("SET").Last().Statement.Text; text != `set blob "raw value"` {
			t.Errorf("text of SET = %q", text)
		}
		get := cache.Calls("GET").Last()
		if get.Statement.Text != "get blob" || !slices.Equal(get.Statement.Targets, []string{"blob"}) {
			t.Errorf("GET: text %q, keys %q", get.Statement.Text, get.Statement.Targets)
		}
		cache.Calls("read blob").Count(1)
		hset := cache.Calls("HSET h").Last()
		if want := `hset h "a b" "q\"t" n 42 f 1.5 e ""`; hset.Statement.Text != want {
			t.Errorf("text of HSET = %q, want %q", hset.Statement.Text, want)
		}
	})
}

func TestStoreRule_FailsBeforeAndAfterEffect(t *testing.T) {
	var setErr, incrErr error
	var got error
	env := redisEnv(t, func(ctx context.Context, c *redis.Client) error {
		setErr = c.Set(ctx, "k", "v", 0).Err()
		incrErr = c.Incr(ctx, "n").Err()
		return nil
	}, &got)

	env.Run(t, func(s *httpenv.Session) {
		cache := s.Store[*redis.Client]()
		cache.On("SET").Fail(dokime.FaultReadOnly)
		cache.On("INCR n").AfterEffect().Fail(dokime.FaultTimeout)
		s.App.POST("/run").Expect()

		if !redis.HasErrorPrefix(setErr, "READONLY") {
			t.Errorf("SET: %v, want a READONLY error", setErr)
		}
		if !errors.Is(incrErr, context.DeadlineExceeded) {
			t.Errorf("INCR: %v, want context.DeadlineExceeded", incrErr)
		}
		client := redisstore.Redis(s)
		ctx := dokime.ContextWithoutStoreCalls(s.Context())
		if err := client.Get(ctx, "k").Err(); !errors.Is(err, redis.Nil) {
			t.Errorf("the failed SET wrote the key: %v", err)
		}
		if n, _ := client.Get(ctx, "n").Int(); n != 1 {
			t.Errorf("n = %d, want 1: the INCR ran before its error", n)
		}
		cache.Calls("*").Count(2)
	})
}

func incrementCounter(ctx context.Context, c *redis.Client) error {
	return c.Watch(ctx, func(tx *redis.Tx) error {
		n, err := tx.Get(ctx, "counter").Int()
		if err != nil && !errors.Is(err, redis.Nil) {
			return err
		}
		_, err = tx.TxPipelined(ctx, func(p redis.Pipeliner) error {
			p.Set(ctx, "counter", n+1, 0)
			return nil
		})
		return err
	}, "counter")
}

func TestStoreRule_ConflictFailsWatchedTransaction(t *testing.T) {
	var attempts int
	var got error
	env := redisEnv(t, func(ctx context.Context, c *redis.Client) error {
		// The application retries the transaction after a conflict.
		for attempts = 1; attempts <= 3; attempts++ {
			if err := incrementCounter(ctx, c); !errors.Is(err, redis.TxFailedErr) {
				return err
			}
		}
		return errors.New("no attempt worked")
	}, &got)

	env.Run(t, func(s *httpenv.Session) {
		cache := s.Store[*redis.Client]()
		cache.On("EXEC").Times(1).Fail(dokime.FaultConflict)
		s.App.POST("/run").Expect()
		if got != nil || attempts != 2 {
			t.Fatalf("attempts = %d, error = %v", attempts, got)
		}
		n, err := redisstore.Redis(s).Get(dokime.ContextWithoutStoreCalls(s.Context()), "counter").Int()
		if err != nil || n != 1 {
			t.Errorf("counter = %d, %v; want 1: the failed EXEC ran its commands", n, err)
		}
		cache.Calls("WATCH counter").Count(2)
		cache.Calls("tx").Count(6)
		execs := cache.Calls("EXEC").Count(2)
		exec0, exec1 := execs.At(0), execs.At(1)
		if exec0.Fault != dokime.FaultConflict || exec1.Injected {
			t.Errorf("EXEC calls = %+v, %+v", exec0, exec1)
		}
		sets := cache.Calls("SET counter").Count(2)
		set0, set1 := sets.At(0), sets.At(1)
		if set0.Tx != exec0.Tx || set1.Tx != exec1.Tx || set0.Tx == set1.Tx {
			t.Errorf("transactions of SET = %d, %d; of EXEC = %d, %d",
				set0.Tx, set1.Tx, exec0.Tx, exec1.Tx)
		}
	})
}

func TestStoreRule_DelayEndsWithContext(t *testing.T) {
	var got error
	env := redisEnv(t, func(ctx context.Context, c *redis.Client) error {
		ctx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
		defer cancel()
		return c.Get(ctx, "k").Err()
	}, &got)

	env.Run(t, func(s *httpenv.Session) {
		s.Store[*redis.Client]().On("read *").Delay(time.Hour)
		s.App.POST("/run").Expect()
		if !errors.Is(got, context.DeadlineExceeded) {
			t.Errorf("error = %v, want context.DeadlineExceeded", got)
		}
	})
}

func TestDialect_ClassifyFindsKeys(t *testing.T) {
	d := redisstore.Dialect()
	tests := []struct {
		text string
		verb string
		kind statement.Kind
		keys []string
	}{
		{"get user:1", "GET", statement.Read, []string{"user:1"}},
		{"mget a b c", "MGET", statement.Read, []string{"a", "b", "c"}},
		{"mset a 1 b 2", "MSET", statement.Write, []string{"a", "b"}},
		{"blpop q1 q2 0", "BLPOP", statement.Write, []string{"q1", "q2"}},
		{"rename old new", "RENAME", statement.Write, []string{"old", "new"}},
		{`set "key with space" v`, "SET", statement.Write, []string{"key with space"}},
		{"eval script 2 k1 k2 arg", "EVAL", statement.Other, []string{"k1", "k2"}},
		{"watch a b", "WATCH", statement.Tx, []string{"a", "b"}},
		{"exec", "EXEC", statement.Tx, nil},
		{"ping", "PING", statement.Other, nil},
		{"", "", statement.Other, nil},
	}
	for _, tt := range tests {
		st := d.Classify(statement.Input{Text: tt.text})
		if st.Verb != tt.verb || st.Kind != tt.kind || !slices.Equal(st.Targets, tt.keys) {
			t.Errorf("Classify(%q) = %+v, want verb=%s kind=%s keys=%q", tt.text, st, tt.verb, tt.kind, tt.keys)
		}
	}
}

type redisSession struct {
	dokime.SessionBase[*redisSession]
	redisstore.RedisMixin
}

func TestMixin_RedisReturnsClientOfSession(t *testing.T) {
	env, err := dokime.NewCustomEnvironment(func(*testing.T, *dokime.FactoryContext) *redisSession {
		return &redisSession{}
	}, redisstore.WithFactory(newClient))
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *redisSession) {
		if s.Redis() != redisstore.Redis(s) {
			t.Error("Redis of the mixin differs from the function Client")
		}
		// dokime binds the mixin of each copy. An unbound mixin panics.
		s.Run("child", func(t *testing.T, child *redisSession) {
			if child.Redis() != redisstore.Redis(child) {
				t.Error("Redis of the mixin differs in the sub-test")
			}
		})
	})
}

func TestWithSubSessionSnapshots_RestoresDataOfParent(t *testing.T) {
	env, err := httpenv.New(func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
		redisstore.WithFactory(newClient, redisstore.WithSubSessionSnapshots()))
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		ctx := s.Context()
		c := redisstore.Redis(s)
		mustOK(t, c.Set(ctx, "a", "1", time.Hour).Err())
		mustOK(t, c.Set(ctx, "keep", "x", 0).Err())

		s.Run("sub", func(t *testing.T, _ *httpenv.Session) {
			mustOK(t, c.Set(ctx, "a", "2", 0).Err())
			mustOK(t, c.Set(ctx, "b", "3", 0).Err())
			mustOK(t, c.Del(ctx, "keep").Err())
			// The sub-test sees its own data.
			if got := c.Get(ctx, "a").Val(); got != "2" {
				t.Errorf("a in sub-test = %q, want 2", got)
			}
		})

		if got := c.Get(ctx, "a").Val(); got != "1" {
			t.Errorf("a = %q, want 1", got)
		}
		if ttl := c.PTTL(ctx, "a").Val(); ttl <= 0 {
			t.Errorf("a must keep its expiry time, PTTL = %v", ttl)
		}
		if got := c.Get(ctx, "keep").Val(); got != "x" {
			t.Errorf("keep = %q, want x", got)
		}
		if n := c.Exists(ctx, "b").Val(); n != 0 {
			t.Error("b of the sub-test must be gone")
		}
		cache := s.Store[*redis.Client]()
		for _, verb := range []string{"SCAN", "DUMP", "FLUSHDB", "RESTORE"} {
			cache.Calls(verb).Count(0)
		}
	})
}

func TestWithSubSessionSnapshots_RejectsWithFork(t *testing.T) {
	fork := func(_ *testing.T, _ *dokime.StoreForkContext, c *redis.Client) (*redis.Client, error) { return c, nil }
	_, err := httpenv.New(func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
		redisstore.WithFactory(newClient, redisstore.WithSubSessionSnapshots(), dokime.WithFork(fork)))
	if err == nil || !strings.Contains(err.Error(), "does not work together with WithFork") {
		t.Fatalf("want an error for WithFork, got %v", err)
	}
}

func mustOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestWithFactory_NilClientFailsTest(t *testing.T) {
	env, err := httpenv.New(func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
		redisstore.WithFactory(func(*testing.T) *redis.Client { return nil }),
	)
	if err != nil {
		t.Fatal(err)
	}

	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env.Run(t, func(*httpenv.Session) {})
	})

	if !failed || !strings.Contains(out, "redisstore: WithFactory: the factory returned a nil *redis.Client") {
		t.Errorf("failed = %v, want a failure that names the nil client; output:\n%s", failed, out)
	}
}

// TestPipeline_KeepsResultsOfOtherCommands checks a pipeline in which 1 command
// finds no key. The pipeline keeps the results of the other commands, as
// without the store.
func TestPipeline_KeepsResultsOfOtherCommands(t *testing.T) {
	var got error
	var value string
	env := redisEnv(t, func(ctx context.Context, c *redis.Client) error {
		if err := c.Set(ctx, "present", "v", 0).Err(); err != nil {
			return err
		}
		pipe := c.Pipeline()
		present := pipe.Get(ctx, "present")
		pipe.Get(ctx, "missing")
		if _, err := pipe.Exec(ctx); err != nil && !errors.Is(err, redis.Nil) {
			return err
		}
		var err error
		value, err = present.Result()
		if err != nil {
			return fmt.Errorf("GET present: %w", err)
		}
		return nil
	}, &got)

	env.Run(t, func(s *httpenv.Session) {
		s.App.POST("/run").Expect().Status(http.StatusOK)
		if got != nil {
			t.Fatalf("application error: %v", got)
		}
		if value != "v" {
			t.Errorf("value = %q, want %q", value, "v")
		}
	})
}

// TestTxPipeline_KeepsResultsOfOtherCommands checks a transaction in which 1
// command finds no key. The transaction keeps the results of the other
// commands, as without the store.
func TestTxPipeline_KeepsResultsOfOtherCommands(t *testing.T) {
	var got error
	env := redisEnv(t, func(ctx context.Context, c *redis.Client) error {
		if err := c.Set(ctx, "present", "v", 0).Err(); err != nil {
			return err
		}
		var present *redis.StringCmd
		_, err := c.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
			present = pipe.Get(ctx, "present")
			pipe.Get(ctx, "missing")
			return nil
		})
		if err != nil && !errors.Is(err, redis.Nil) {
			return err
		}
		if v, getErr := present.Result(); getErr != nil || v != "v" {
			return fmt.Errorf("GET present = %q, %w; want \"v\", nil", v, getErr)
		}
		return nil
	}, &got)

	env.Run(t, func(s *httpenv.Session) {
		s.App.POST("/run").Expect().Status(http.StatusOK)
		if got != nil {
			t.Fatalf("application error: %v", got)
		}
	})
}

// TestStoreRule_AfterEffectFailsGetOfMissingKey checks that an AfterEffect rule
// on GET fails the command also if the key does not exist. The command ran.
// The rule replaces the answer of the command.
func TestStoreRule_AfterEffectFailsGetOfMissingKey(t *testing.T) {
	var got error
	env := redisEnv(t, func(ctx context.Context, c *redis.Client) error {
		return c.Get(ctx, "missing").Err()
	}, &got)

	env.Run(t, func(s *httpenv.Session) {
		s.Store[*redis.Client]().On("GET").AfterEffect().Fail(dokime.FaultReadOnly)
		s.App.POST("/run").Expect().Status(http.StatusOK)
		if errors.Is(got, redis.Nil) || got == nil {
			t.Errorf("GET error = %v, want the error of the rule", got)
		}
	})
}

func TestWithDialect_GetsTheArgumentsOfACommand(t *testing.T) {
	var mu sync.Mutex
	var inputs []statement.Input
	d := redisstore.Dialect()
	classify := d.Classify
	d.Classify = func(in statement.Input) statement.Statement {
		mu.Lock()
		inputs = append(inputs, in)
		mu.Unlock()
		return classify(in)
	}
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			client := redisstore.Redis(s)
			mux := http.NewServeMux()
			mux.HandleFunc("POST /run", func(_ http.ResponseWriter, r *http.Request) {
				_ = client.Set(r.Context(), "k", "a b", 0).Err()
			})
			return mux
		},
		redisstore.WithFactory(newClient, dokime.WithDialect(d)),
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *httpenv.Session) {
		s.App.POST("/run").Expect().Status(http.StatusOK)
	})

	mu.Lock()
	defer mu.Unlock()
	want := statement.Input{Text: `set k "a b"`, Args: []string{"set", "k", "a b"}}
	if !slices.ContainsFunc(inputs, func(in statement.Input) bool {
		return in.Text == want.Text && slices.Equal(in.Args, want.Args)
	}) {
		t.Errorf("the dialect got %+v, want an input %+v", inputs, want)
	}
}
