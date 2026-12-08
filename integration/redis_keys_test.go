package integration_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/redis/go-redis/v9"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/sollniss/dokime/statement"
	"github.com/sollniss/dokime/x/redisstore"
)

// redisKeyCommands has 1 example for each command of the Redis dialect. The
// test compares the keys of the dialect with the keys that Redis itself
// returns for COMMAND GETKEYS.
//
//nolint:gochecknoglobals // A read-only table.
var redisKeyCommands = []string{
	"GET k", "STRLEN k", "GETRANGE k 0 1", "SUBSTR k 0 1", "HGET k f", "HGETALL k", "HMGET k f g",
	"HEXISTS k f", "HKEYS k", "HVALS k", "HLEN k", "HSTRLEN k f", "HRANDFIELD k", "HSCAN k 0",
	"LRANGE k 0 1", "LLEN k", "LINDEX k 0", "LPOS k e", "SMEMBERS k", "SISMEMBER k m",
	"SMISMEMBER k m n", "SCARD k", "SRANDMEMBER k", "SSCAN k 0", "ZRANGE k 0 1",
	"ZRANGEBYSCORE k 0 1", "ZRANGEBYLEX k - +", "ZREVRANGE k 0 1", "ZREVRANGEBYSCORE k 1 0",
	"ZREVRANGEBYLEX k + -", "ZSCORE k m", "ZMSCORE k m n", "ZCARD k", "ZRANK k m", "ZREVRANK k m",
	"ZCOUNT k 0 1", "ZLEXCOUNT k - +", "ZSCAN k 0", "ZRANDMEMBER k", "TTL k", "PTTL k",
	"EXPIRETIME k", "PEXPIRETIME k", "TYPE k", "DUMP k", "GETBIT k 0", "BITCOUNT k", "BITPOS k 1",
	"XRANGE k - +", "XREVRANGE k + -", "XLEN k", "XPENDING k g", "GEOPOS k m", "GEODIST k m n",
	"GEOHASH k m", "GEORADIUS_RO k 0 0 1 km", "GEORADIUSBYMEMBER_RO k m 1 km",
	"GEOSEARCH k FROMMEMBER m BYRADIUS 1 km", "SORT_RO k",
	"MGET a b", "EXISTS a b", "TOUCH a b", "SINTER a b", "SUNION a b", "SDIFF a b", "PFCOUNT a b",
	"LCS a b", "SINTERCARD 2 a b LIMIT 1", "ZINTER 2 a b WITHSCORES", "ZUNION 2 a b",
	"ZDIFF 2 a b", "XINFO STREAM s", "XINFO CONSUMERS s g", "OBJECT ENCODING k", "MEMORY USAGE k",
	"XREAD COUNT 1 STREAMS a b 0 0", "XREADGROUP GROUP g c STREAMS a >", "XGROUP CREATE s g $",
	"ZUNIONSTORE d 2 a b WEIGHTS 1 2", "ZINTERSTORE d 1 a", "ZDIFFSTORE d 2 a b", "LMPOP 2 a b LEFT",
	"ZMPOP 1 a MIN", "BLMPOP 0 2 a b LEFT", "BZMPOP 0 1 a MIN", "BITOP AND d a b",
	"GEOSEARCHSTORE d s FROMMEMBER m BYRADIUS 1 km", "SORT k", "SORT k BY w_* STORE d",
	"GEORADIUS k 0 0 1 km STORE d", "GEORADIUSBYMEMBER k m 1 km STOREDIST d",
	"SET k v", "SETNX k v", "SETEX k 1 v", "PSETEX k 1 v", "INCR k", "INCRBY k 1", "INCRBYFLOAT k 1",
	"DECR k", "DECRBY k 1", "APPEND k v", "GETSET k v", "GETDEL k", "GETEX k", "SETRANGE k 0 v",
	"EXPIRE k 1", "PEXPIRE k 1", "EXPIREAT k 1", "PEXPIREAT k 1", "PERSIST k", "HSET k f v",
	"HSETNX k f v", "HMSET k f v", "HDEL k f", "HINCRBY k f 1", "HINCRBYFLOAT k f 1",
	"HEXPIRE k 1 FIELDS 1 f", "HPEXPIRE k 1 FIELDS 1 f", "LPUSH k v", "RPUSH k v", "LPUSHX k v",
	"RPUSHX k v", "LPOP k", "RPOP k", "LSET k 0 v", "LREM k 0 v", "LTRIM k 0 1",
	"LINSERT k BEFORE p v", "SADD k m", "SREM k m", "SPOP k", "ZADD k 1 m", "ZREM k m",
	"ZINCRBY k 1 m", "ZPOPMIN k", "ZPOPMAX k", "ZREMRANGEBYSCORE k 0 1", "ZREMRANGEBYRANK k 0 1",
	"ZREMRANGEBYLEX k - +", "SETBIT k 0 1", "BITFIELD k GET u8 0", "PFADD k e", "XADD k * f v",
	"XDEL k 0-1", "XTRIM k MAXLEN 1", "XACK k g 0-1", "XCLAIM k g c 0 0-1", "XAUTOCLAIM k g c 0 0",
	"GEOADD k 0 0 m", "RESTORE k 0 v", "DEL a b", "UNLINK a b", "SINTERSTORE d a b",
	"SUNIONSTORE d a b", "SDIFFSTORE d a b", "PFMERGE d a b", "BLPOP a b 0", "BRPOP a b 0",
	"BZPOPMIN a b 0", "BZPOPMAX a b 0", "RENAME a b", "RENAMENX a b", "RPOPLPUSH a b",
	"LMOVE a b LEFT RIGHT", "SMOVE a b m", "COPY a b", "BRPOPLPUSH a b 0",
	"BLMOVE a b LEFT RIGHT 0", "ZRANGESTORE d s 0 1", "MSET a 1 b 2", "MSETNX a 1 b 2",
	"EVAL s 2 a b x", "EVALSHA s 1 a", "EVAL_RO s 1 a", "EVALSHA_RO s 1 a", "FCALL f 1 a",
	"FCALL_RO f 1 a", "WATCH a b",
}

// redisStartAttempts is the number of times that startRedis starts the
// container.
const redisStartAttempts = 4

// startRedis starts a Redis server in a container. Docker gives the container
// a port of the host from the range that the kernel also uses for the sockets
// of the other tests. If a socket of this process has the port, the start
// fails. Docker uses the next port for the next start. So startRedis starts
// the container again after a failure.
func startRedis(ctx context.Context, t *testing.T) testcontainers.Container {
	t.Helper()
	var errs []error
	for range redisStartAttempts {
		container, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
			Image:        "redis:7.4-alpine",
			ExposedPorts: []string{"6379/tcp"},
			WaitingFor:   wait.ForLog("Ready to accept connections"),
			Started:      true,
		})
		if err == nil {
			testcontainers.CleanupContainer(t, container)
			return container
		}
		errs = append(errs, err)
		if termErr := testcontainers.TerminateContainer(container); termErr != nil {
			errs = append(errs, termErr)
		}
	}
	t.Fatalf("redis container: %v", errors.Join(errs...))
	return nil
}

func TestRedisDialect_KeysMatchRedis(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	container := startRedis(ctx, t)
	addr, err := container.PortEndpoint(ctx, "6379/tcp", "")
	if err != nil {
		t.Fatal(err)
	}
	client := redis.NewClient(&redis.Options{Addr: addr})
	t.Cleanup(func() { _ = client.Close() })

	dialect := redisstore.Dialect()
	for _, cmd := range redisKeyCommands {
		args := strings.Fields(cmd)
		doArgs := []any{"COMMAND", "GETKEYS"}
		for _, a := range args {
			doArgs = append(doArgs, a)
		}
		res, getErr := client.Do(ctx, doArgs...).StringSlice()
		if getErr != nil {
			t.Errorf("%s: COMMAND GETKEYS: %v", cmd, getErr)
			continue
		}
		if got := dialect.Classify(statement.Input{Text: cmd}).Targets; !slices.Equal(got, res) {
			t.Errorf("%s: dialect keys %q, Redis keys %q", cmd, got, res)
		}
	}
}
