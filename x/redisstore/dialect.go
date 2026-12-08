package redisstore

import (
	"slices"
	"strconv"
	"strings"

	"github.com/redis/go-redis/v9"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/statement"
)

// Dialect returns the [dokime.StoreDialect] of Redis with the errors of the
// go-redis client. The verb of a statement is the command in upper case. The
// targets are the keys that Redis returns for COMMAND GETKEYS. A command that
// the dialect does not know is [statement.Other] and has no keys.
//
// The dialect gives these errors for the faults:
//
//   - [dokime.FaultConflict] gives redis.TxFailedErr.
//   - [dokime.FaultReadOnly] gives a READONLY error.
//   - [dokime.FaultTxAborted] gives an EXECABORT error.
//   - The other faults give a [*dokime.StoreFaultError].
func Dialect() dokime.StoreDialect {
	d := dialect{}
	return dokime.StoreDialect{Classify: d.Classify, FaultError: d.FaultError}
}

type dialect struct{}

func (dialect) FaultError(fc dokime.FaultContext) error {
	switch fc.Fault {
	case dokime.FaultConflict:
		return redis.TxFailedErr
	case dokime.FaultReadOnly:
		return redisError("READONLY You can't write against a read only replica.")
	case dokime.FaultTxAborted:
		return redisError("EXECABORT Transaction discarded because of previous errors.")
	case dokime.FaultDeadlock, dokime.FaultDuplicate, dokime.FaultConnLost, dokime.FaultTimeout:
		return nil
	default:
		return nil
	}
}

// txEffects maps the commands of a Redis transaction to their effect. The
// commands for watched keys have no effect.
//
//nolint:gochecknoglobals // A read-only table.
var txEffects = map[string]statement.TxEffect{
	"multi": statement.TxBegin, "exec": statement.TxCommit, "discard": statement.TxRollback,
}

// Classify classifies a command by its arguments. If the input has no
// arguments, Classify splits the text of the command into them.
func (dialect) Classify(in statement.Input) statement.Statement {
	args := in.Args
	if args == nil {
		args = splitCommand(in.Text)
	}
	if len(args) == 0 {
		return statement.Statement{Kind: statement.Other}
	}
	name := strings.ToLower(args[0])
	spec, ok := commands[name]
	if !ok {
		return statement.Statement{Verb: strings.ToUpper(name), Kind: statement.Other}
	}
	kind := spec.kind
	if spec.storeWrites && hasStore(args) {
		kind = statement.Write
	}
	return statement.Statement{
		Verb: spec.verb, Kind: kind, Targets: spec.keys(args), TxEffect: txEffects[name],
	}
}

// redisError is an error of the Redis server. It implements [redis.Error],
// so redis.HasErrorPrefix works with it.
type redisError string

func (e redisError) Error() string { return string(e) }

// RedisError marks the type as an error of the server for the go-redis client.
func (redisError) RedisError() {}

// commandSpec describes a command: its kind and the positions of its keys.
// The positions are the positions of the COMMAND reply of Redis. The field
// first holds the index of the first key. The last key has its index in the
// field last. The field step holds the distance between 2 keys.
//
// The index 0 is the name of the command. A negative value of the field last
// counts from the end. If the field first is 0, the command has no keys. If
// the field first is -1, the arguments give the number of keys, as in EVAL.
//
// A command with keys at other positions has the function keysOf instead.
// A command that writes only with a STORE option has storeWrites set.
type commandSpec struct {
	verb              string
	kind              statement.Kind
	first, last, step int
	keysOf            func(args []string) []string
	storeWrites       bool
}

func (c commandSpec) keys(args []string) []string {
	if c.keysOf != nil {
		return c.keysOf(args)
	}
	if c.first == -1 {
		// The second argument is the number of keys, as for EVAL. The keys
		// come after it.
		return countedKeys(args, 2)
	}
	if c.first == 0 || c.first >= len(args) {
		return nil
	}
	last := c.last
	if last < 0 {
		last = len(args) + last
	}
	last = min(last, len(args)-1)
	if last < c.first {
		return nil
	}
	if c.step == 1 {
		// Copy the keys so the result does not retain non-key arguments.
		return slices.Clone(args[c.first : last+1])
	}
	out := make([]string, 0, (last-c.first)/c.step+1)
	for i := c.first; i <= last; i += c.step {
		out = append(out, args[i])
	}
	return out
}

// countedKeys returns the keys after the number of keys at the index. An
// example is ZINTER, where the number of keys comes before the keys.
func countedKeys(args []string, index int) []string {
	if len(args) <= index {
		return nil
	}
	n, err := strconv.Atoi(args[index])
	if err != nil || n <= 0 {
		return nil
	}
	return args[min(index+1, len(args)):min(index+1+n, len(args))]
}

// counted returns the function for the keys after the number at the index.
func counted(index int) func([]string) []string {
	return func(args []string) []string { return countedKeys(args, index) }
}

// destAndCounted returns the destination key at index 1 and the keys after
// the number at index 2, as for ZUNIONSTORE.
func destAndCounted(args []string) []string {
	if len(args) < 2 {
		return nil
	}
	return append([]string{args[1]}, countedKeys(args, 2)...)
}

// keyAt returns the function for the key at the index. An example is XINFO,
// where the index 1 is a subcommand.
func keyAt(index int) func([]string) []string {
	return func(args []string) []string {
		if len(args) <= index {
			return nil
		}
		return args[index : index+1]
	}
}

// keyAndStore returns the key at index 1 and the keys after the STORE and
// STOREDIST options, as for SORT.
func keyAndStore(args []string) []string {
	if len(args) < 2 {
		return nil
	}
	out := []string{args[1]}
	for i := 2; i+1 < len(args); i++ {
		if opt := strings.ToUpper(args[i]); opt == "STORE" || opt == "STOREDIST" {
			out = append(out, args[i+1])
			i++
		}
	}
	return out
}

// hasStore reports whether the arguments have a STORE or a STOREDIST option.
func hasStore(args []string) bool {
	for _, a := range args[min(2, len(args)):] {
		if opt := strings.ToUpper(a); opt == "STORE" || opt == "STOREDIST" {
			return true
		}
	}
	return false
}

// streamKeys returns the keys of XREAD and XREADGROUP. After STREAMS, the
// first half of the arguments are keys and the second half are IDs.
func streamKeys(args []string) []string {
	for i, a := range args {
		if strings.EqualFold(a, "STREAMS") {
			rest := args[i+1:]
			return rest[:len(rest)/2]
		}
	}
	return nil
}

// fromIndex returns the function for the keys from the index to the end, as
// for BITOP.
func fromIndex(index int) func([]string) []string {
	return func(args []string) []string {
		if len(args) <= index {
			return nil
		}
		return args[index:]
	}
}

func spec(kind statement.Kind, first, last, step int) commandSpec {
	return commandSpec{kind: kind, first: first, last: last, step: step}
}

var commands = buildCommands() //nolint:gochecknoglobals // A read-only table.

func buildCommands() map[string]commandSpec {
	m := map[string]commandSpec{}
	add := func(s commandSpec, names ...string) {
		for _, n := range names {
			s.verb = strings.ToUpper(n)
			m[n] = s
		}
	}
	custom := func(kind statement.Kind, keysOf func([]string) []string, names ...string) {
		add(commandSpec{kind: kind, keysOf: keysOf}, names...)
	}
	read, write, tx := statement.Read, statement.Write, statement.Tx
	add(spec(read, 1, 1, 1),
		"get", "strlen", "getrange", "substr", "hget", "hgetall", "hmget", "hexists", "hkeys",
		"hvals", "hlen", "hstrlen", "hrandfield", "hscan", "lrange", "llen", "lindex", "lpos",
		"smembers", "sismember", "smismember", "scard", "srandmember", "sscan", "zrange",
		"zrangebyscore", "zrangebylex", "zrevrange", "zrevrangebyscore", "zrevrangebylex",
		"zscore", "zmscore", "zcard", "zrank", "zrevrank", "zcount", "zlexcount", "zscan",
		"zrandmember", "ttl", "pttl", "expiretime", "pexpiretime", "type", "dump", "getbit",
		"bitcount", "bitpos", "xrange", "xrevrange", "xlen", "xpending", "geopos",
		"geodist", "geohash", "georadius_ro", "georadiusbymember_ro", "geosearch",
		"json.get", "json.type", "json.strlen", "json.arrlen", "json.objkeys", "sort_ro")
	add(spec(read, 1, -1, 1), "mget", "exists", "touch", "sinter", "sunion", "sdiff", "pfcount")
	add(spec(read, 1, 2, 1), "lcs")
	custom(read, counted(1), "sintercard", "zinter", "zunion", "zdiff")
	custom(read, keyAt(2), "xinfo", "object", "memory")
	custom(read, streamKeys, "xread")
	custom(write, streamKeys, "xreadgroup")
	custom(write, keyAt(2), "xgroup")
	custom(write, destAndCounted, "zunionstore", "zinterstore", "zdiffstore")
	custom(write, counted(1), "lmpop", "zmpop")
	custom(write, counted(2), "blmpop", "bzmpop")
	custom(write, fromIndex(2), "bitop")
	add(spec(write, 1, 2, 1), "geosearchstore")
	for _, n := range []string{"sort", "georadius", "georadiusbymember"} {
		add(commandSpec{kind: read, keysOf: keyAndStore, storeWrites: true}, n)
	}
	add(spec(write, 1, 1, 1),
		"set", "setnx", "setex", "psetex", "incr", "incrby", "incrbyfloat", "decr", "decrby",
		"append", "getset", "getdel", "getex", "setrange", "expire", "pexpire", "expireat",
		"pexpireat", "persist", "hset", "hsetnx", "hmset", "hdel", "hincrby", "hincrbyfloat",
		"hexpire", "hpexpire", "lpush", "rpush", "lpushx", "rpushx", "lpop", "rpop", "lset",
		"lrem", "ltrim", "linsert", "sadd", "srem", "spop", "zadd", "zrem", "zincrby",
		"zpopmin", "zpopmax", "zremrangebyscore", "zremrangebyrank", "zremrangebylex",
		"setbit", "bitfield", "pfadd", "xadd", "xdel", "xtrim", "xack", "xclaim",
		"xautoclaim", "geoadd", "restore", "json.set", "json.del", "json.arrappend",
		"json.numincrby")
	add(spec(write, 1, -1, 1), "del", "unlink", "sinterstore", "sunionstore", "sdiffstore",
		"pfmerge")
	add(spec(write, 1, -2, 1), "blpop", "brpop", "bzpopmin", "bzpopmax")
	add(spec(write, 1, 2, 1), "rename", "renamenx", "rpoplpush", "lmove", "smove", "copy",
		"brpoplpush", "blmove", "zrangestore")
	add(spec(write, 1, -1, 2), "mset", "msetnx")
	add(spec(statement.Other, -1, 0, 0), "eval", "evalsha", "eval_ro", "evalsha_ro",
		"fcall", "fcall_ro")
	add(spec(tx, 0, 0, 0), "multi", "exec", "discard", "unwatch")
	add(spec(tx, 1, -1, 1), "watch")
	return m
}

// splitCommand splits the text of a command into its arguments. An argument
// in double quotes is a Go string literal, as [commandText] writes it.
func splitCommand(text string) []string {
	var args []string
	for i := 0; i < len(text); {
		switch text[i] {
		case ' ':
			i++
		case '"':
			end := quotedEnd(text, i)
			s, err := strconv.Unquote(text[i:end])
			if err != nil {
				s = text[i+1 : max(end-1, i+1)]
			}
			args = append(args, s)
			i = end
		default:
			end := strings.IndexByte(text[i:], ' ')
			if end < 0 {
				end = len(text) - i
			}
			args = append(args, text[i:i+end])
			i += end
		}
	}
	return args
}

// quotedEnd returns the index after the quote that ends the string literal at
// i, or the end of the text.
func quotedEnd(text string, i int) int {
	for j := i + 1; j < len(text); j++ {
		switch text[j] {
		case '\\':
			j++
		case '"':
			return j + 1
		}
	}
	return len(text)
}
