package redisstore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/sollniss/dokime"
)

// option is an option of this package for [WithFactory].
type option struct {
	name  string
	apply func(*config)
}

// ApplyStore implements [dokime.StoreOption].
func (o option) ApplyStore(*dokime.StoreConfig) error {
	return errors.New("redisstore: " + o.name + ": the option is for a Redis store; give it to WithFactory")
}

// config holds the options of this package for 1 store.
type config struct {
	snapshots bool
}

// WithSubSessionSnapshots keeps the data of each [dokime.SessionBase.Run]
// sub-session separate from its parent test. When a sub-session starts, the
// store copies all keys of the selected database. When the sub-session ends,
// the store restores the copy. The copy takes time for each key, so use the option for
// fixtures, not for a large database.
//
// The copy holds only keys. The expiry time of a key restarts at the start of
// the sub-session. The copy is in place, so a sub-session that calls
// t.Parallel fails the test. The option does not work together with
// [dokime.WithFork].
func WithSubSessionSnapshots() dokime.StoreOption {
	return option{name: "WithSubSessionSnapshots", apply: func(c *config) { c.snapshots = true }}
}

func snapshotFork(_ *testing.T, c *dokime.StoreForkContext, client *redis.Client) (*redis.Client, error) {
	snap, err := takeSnapshot(c.Context(), client)
	if err != nil {
		return nil, fmt.Errorf("redisstore: snapshot fork: %w", err)
	}
	c.Rollback(func() error {
		if restoreErr := snap.restore(client); restoreErr != nil {
			return fmt.Errorf("redisstore: snapshot restore: %w", restoreErr)
		}
		return nil
	})
	return client, nil
}

// snapshot is a copy of the keys of a database.
type snapshot []snapshotKey

type snapshotKey struct {
	key string
	// ttl is the time until the key expires, or 0 for a key without an
	// expiry time.
	ttl time.Duration
	// value is the result of DUMP.
	value string
}

// takeSnapshot copies the keys of the database of the client. The commands
// have the mark of [inCommandKey], so the hook does not record them.
func takeSnapshot(ctx context.Context, client *redis.Client) (snapshot, error) {
	ctx = context.WithValue(ctx, inCommandKey{}, true)
	var keys []string
	var cursor uint64
	for {
		batch, next, err := client.Scan(ctx, cursor, "", 1000).Result()
		if err != nil {
			return nil, err
		}
		keys = append(keys, batch...)
		if next == 0 {
			break
		}
		cursor = next
	}
	// SCAN can return a key more than once.
	slices.Sort(keys)
	keys = slices.Compact(keys)

	pipe := client.Pipeline()
	ttls := make([]*redis.DurationCmd, len(keys))
	values := make([]*redis.StringCmd, len(keys))
	for i, key := range keys {
		ttls[i] = pipe.PTTL(ctx, key)
		values[i] = pipe.Dump(ctx, key)
	}
	// A key can expire after SCAN. Its DUMP then returns redis.Nil, so the
	// loop checks the error of each command.
	if _, err := pipe.Exec(ctx); err != nil && !errors.Is(err, redis.Nil) {
		return nil, err
	}
	snap := make(snapshot, 0, len(keys))
	for i, key := range keys {
		value, err := values[i].Result()
		if errors.Is(err, redis.Nil) {
			continue
		}
		if err != nil {
			return nil, err
		}
		ttl, err := ttls[i].Result()
		if err != nil {
			return nil, err
		}
		snap = append(snap, snapshotKey{key: key, ttl: restoreTTL(ttl), value: value})
	}
	return snap, nil
}

// restoreTTL returns the TTL argument of RESTORE for the result of PTTL.
// go-redis returns -1 nanoseconds for a key without an expiry time. RESTORE
// takes 0 for such a key, so a key that expires now gets 1 millisecond.
func restoreTTL(pttl time.Duration) time.Duration {
	switch {
	case pttl < 0:
		return 0
	case pttl < time.Millisecond:
		return time.Millisecond
	default:
		return pttl
	}
}

// restore empties the database of the client and restores the keys. The
// context is [context.Background], because the context of the sub-session ends
// before its cleanup runs.
func (s snapshot) restore(client *redis.Client) error {
	ctx := context.WithValue(context.Background(), inCommandKey{}, true)
	pipe := client.Pipeline()
	pipe.FlushDB(ctx)
	for _, k := range s {
		pipe.RestoreReplace(ctx, k.key, k.ttl, k.value)
	}
	_, err := pipe.Exec(ctx)
	return err
}
