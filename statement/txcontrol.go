package statement

import (
	"slices"
	"strings"

	"github.com/sollniss/dokime/statement/sqlscan"
)

// TxEffect is the effect of a statement on the transaction of the
// application.
type TxEffect uint8

// The effects of a statement on the transaction.
const (
	// TxNone is a statement that does not start or end a transaction.
	TxNone TxEffect = iota
	// TxBegin starts a transaction: BEGIN, START TRANSACTION, or MULTI in
	// Redis.
	TxBegin
	// TxCommit commits the transaction: COMMIT, END, or EXEC in Redis.
	TxCommit
	// TxRollback rolls back the transaction: ROLLBACK, ABORT, or DISCARD in
	// Redis.
	TxRollback
	// TxSavepoint creates a savepoint in the transaction.
	TxSavepoint
	// TxRelease releases a savepoint.
	TxRelease
	// TxRollbackTo rolls back to a savepoint. The transaction stays open.
	TxRollbackTo
	// TxImplicitCommit ends the transaction in another way. Examples are a
	// statement that commits implicitly, as CREATE TABLE in MySQL, and a
	// PREPARE TRANSACTION.
	TxImplicitCommit
)

// String returns the name of the effect, for messages.
func (e TxEffect) String() string {
	switch e {
	case TxBegin:
		return "begin"
	case TxCommit:
		return "commit"
	case TxRollback:
		return "rollback"
	case TxSavepoint:
		return "savepoint"
	case TxRelease:
		return "release"
	case TxRollbackTo:
		return "rollback-to"
	case TxImplicitCommit:
		return "implicit-commit"
	case TxNone:
		return "none"
	default:
		return "unknown"
	}
}

// Ends reports whether the effect ends the transaction.
func (e TxEffect) Ends() bool {
	return e == TxCommit || e == TxRollback || e == TxImplicitCommit
}

// TxControl is the effect of a SQL text on the transaction of the
// application.
type TxControl struct {
	// Effect is the effect of the first statement of the text.
	Effect TxEffect
	// Chain is true for COMMIT AND CHAIN and ROLLBACK AND CHAIN.
	Chain bool
	// More is true if more statements follow the first statement. TxControl
	// sets More only for an Effect other than TxNone. A store adapter can
	// reject such a text, because it cannot see the later statements.
	More bool
	// Later is the effect of the first later statement that begins or ends a
	// transaction, for example the COMMIT of "INSERT ...; COMMIT". TxControl
	// sets Later only for the Effect TxNone. A store adapter can reject such a
	// text, as for More.
	Later TxEffect
}

// txControlWordLimit is the number of first words that TxControl reads.
const txControlWordLimit = 8

// TxControl returns the effect of a SQL text on the transaction. It reads the
// first words of the first statement. If the first statement has no effect,
// it also reads the first words of the later statements.
func (d *SQLDialect) TxControl(text string) TxControl {
	first := sqlscan.FirstWord(text, d.Syntax)
	// Without a semicolon and without a block, the text has only 1 statement.
	if !mayHaveLater(text) && (first == "" || (!isTxWord(first) && d.ImplicitCommit == nil)) {
		return TxControl{}
	}
	if e, ok := d.cache.load(text); ok {
		return e.ctl
	}
	return d.txControl(text, first)
}

// txControl is [SQLDialect.TxControl] without the cache. first is the first
// word of the text, or "" for a text that does not start with a word.
func (d *SQLDialect) txControl(text, first string) TxControl {
	h := SQLHead{text: text, syn: d.Syntax, first: first}
	ctl := d.headControl(&h)
	if ctl.Effect != TxNone {
		h.splitFirst()
		ctl.More = h.found && sqlscan.HasStatement(h.rest, h.syn)
		return ctl
	}
	if mayHaveLater(text) {
		// The first statement has no effect, so laterEffect can read it again.
		ctl.Later = d.laterEffect(text)
	}
	return ctl
}

// mayHaveLater reports whether laterEffect can find a statement: in a text
// with a semicolon, or in a text with a BEGIN. In SQL Server, the statements
// of a block need no semicolons, as in BEGIN TRY COMMIT END TRY. The check
// reads only bytes, so a BEGIN in a quoted text or a comment also counts.
func mayHaveLater(text string) bool {
	return strings.IndexByte(text, ';') >= 0 || containsBegin(text)
}

// containsBegin reports whether the text has the letters of BEGIN, in any
// case. It does not allocate.
func containsBegin(text string) bool {
	const word = "BEGIN"
	for i := 0; i+len(word) <= len(text); i++ {
		// The check of the first letter keeps EqualFold off most bytes.
		if text[i]|0x20 == 'b' && strings.EqualFold(text[i:i+len(word)], word) {
			return true
		}
	}
	return false
}

// headControl returns the effect of the first statement of the head, without
// More and Later.
func (d *SQLDialect) headControl(h *SQLHead) TxControl {
	var ctl TxControl
	if h.first == "" {
		return ctl
	}
	if isTxWord(h.first) {
		ctl.Effect, ctl.Chain = baseTxEffect(h.Words(), d.Syntax.BlockBodies)
	}
	if ctl.Effect == TxNone && d.ImplicitCommit != nil {
		// The function of the dialect gets a copy, so the head of a dialect
		// without the function needs no allocation.
		hook := *h
		if d.ImplicitCommit(&hook) {
			ctl.Effect = TxImplicitCommit
		}
		*h = hook
	}
	return ctl
}

// laterEffect returns the effect of the first transaction statement after the
// first words of the first statement, or TxNone. laterEffect reads the text
// once, without a search for the end of a block. laterEffect uses these
// rules:
//
//   - laterEffect reads the first words of each later statement, as
//     headControl does.
//   - After the BEGIN of a block, laterEffect also reads each transaction word
//     inside a statement. The statements of a block can run now. In SQL
//     Server, these statements need no semicolons, as in BEGIN TRY COMMIT END
//     TRY.
//   - After the BEGIN of a block or a CASE, an END can end the block. So an END
//     does not count.
//
// So laterEffect also finds a transaction statement that does not run now. A
// store adapter then rejects the text, also if the database can run the text
// safely.
func (d *SQLDialect) laterEffect(text string) TxEffect {
	var s laterScan
	for i := 0; i < len(text); {
		tok, ok := sqlscan.Next(text, i, d.Syntax)
		if !ok {
			return TxNone
		}
		i = tok.End
		if tok.Blank() {
			continue
		}
		atStart, afterDot := s.start, s.dot
		s.start = tok.Kind == sqlscan.Punct && text[tok.Start] == ';'
		s.dot = tok.Kind == sqlscan.Punct && text[tok.Start] == '.'
		// A word after a dot is a part of a name, as in t.commit.
		if tok.Kind != sqlscan.Word || afterDot {
			continue
		}
		if e := d.wordEffect(&s, text[tok.Start:], tok.Text(text), atStart); e != TxNone {
			return e
		}
	}
	return TxNone
}

// laterScan is the state of [SQLDialect.laterEffect] before a token.
type laterScan struct {
	// start is true if the token starts a statement.
	start bool
	// dot is true after a dot.
	dot bool
	// block is true after the BEGIN of a block.
	block bool
	// blockEnd is true if an END can end a block: after the BEGIN of a block
	// or a CASE.
	blockEnd bool
}

// wordEffect returns the effect of the transaction statement that starts with
// the word, or TxNone. rest is the text from the word. If the word starts a
// statement, atStart is true. wordEffect adds what the word opens to s.
func (d *SQLDialect) wordEffect(s *laterScan, rest, word string, atStart bool) TxEffect {
	isEnd := sqlscan.WordIs(word, wordEnd)
	switch {
	case atStart && (!isEnd || !s.blockEnd):
		h := SQLHead{text: rest, syn: d.Syntax, first: word}
		if e := d.headControl(&h).Effect; e == TxBegin || e.Ends() {
			return e
		}
	case s.block && !isEnd && isTxWord(word):
		if e, _ := baseTxEffect(sqlscan.Words(rest, d.Syntax, txControlWordLimit), true); e == TxBegin || e.Ends() {
			return e
		}
	}
	switch {
	case sqlscan.WordIs(word, wordBegin):
		if beginsBlock(sqlscan.Words(rest, d.Syntax, beginBlockWords)) {
			s.block, s.blockEnd = true, true
		}
	case sqlscan.WordIs(word, "CASE"):
		s.blockEnd = true
	}
	return TxNone
}

// beginBlockWords is the number of the words that [beginsBlock] reads.
const beginBlockWords = 3

// beginOptions are the words that can follow the BEGIN of a transaction.
//
//nolint:gochecknoglobals // A read-only table.
var beginOptions = [...]string{
	wordTransaction, "TRAN", "WORK", "ISOLATION", "READ", "NOT", "DEFERRABLE",
	"DEFERRED", "IMMEDIATE", "EXCLUSIVE", "CONCURRENT", "DISTRIBUTED",
}

// beginsBlock reports whether a statement with these first words, the first
// of which is BEGIN, starts a block of statements and not a transaction.
// Examples are BEGIN TRY in SQL Server and BEGIN NOT ATOMIC in MariaDB.
func beginsBlock(words []string) bool {
	if len(words) < 2 {
		return false
	}
	if words[1] == "NOT" {
		return len(words) > 2 && words[2] == "ATOMIC"
	}
	return !slices.Contains(beginOptions[:], words[1])
}

// SQLHead is the start of the first statement of a SQL text: its first words.
// A [SQLDialect.ImplicitCommit] function receives it. Only that function can
// use it, during its call.
type SQLHead struct {
	text  string
	syn   sqlscan.Syntax
	first string

	// split is true after the search for the end of the first statement. The
	// search can read the whole text, so it runs only when needed.
	split bool
	// stmt is the first statement of the text.
	stmt string
	// rest is the text after the first statement.
	rest string
	// found is the result of the search.
	found bool
	// words is the result of Words.
	words []string
}

// First returns the first word of the statement as it is in the text. To
// compare it with a keyword, use [sqlscan.WordIs].
func (h *SQLHead) First() string { return h.first }

// Words returns the first words of the statement, with the ASCII letters in
// upper case, as [sqlscan.Words] does. The result has at most 8 words. Do not
// change the slice.
func (h *SQLHead) Words() []string {
	if h.words == nil {
		h.splitFirst()
		h.words = sqlscan.Words(h.stmt, h.syn, txControlWordLimit)
	}
	return h.words
}

// splitFirst finds the first statement of the text and the text after it.
func (h *SQLHead) splitFirst() {
	if !h.split {
		h.stmt, h.rest, h.found = sqlscan.FirstStatement(h.text, h.syn)
		h.split = true
	}
}

// txWords are the first words of the transaction statements that all SQL
// dialects share.
//
//nolint:gochecknoglobals // A read-only table.
var txWords = [...]string{
	wordBegin, wordStart, "COMMIT", wordEnd, "ROLLBACK", "ABORT", "SAVEPOINT", "RELEASE", "PREPARE",
}

// The words that more than 1 rule reads.
const (
	wordAlter       = "ALTER"
	wordBegin       = "BEGIN"
	wordCreate      = "CREATE"
	wordEnd         = "END"
	wordStart       = "START"
	wordTransaction = "TRANSACTION"
)

func isTxWord(word string) bool {
	for _, w := range txWords {
		if sqlscan.WordIs(word, w) {
			return true
		}
	}
	return false
}

// baseTxEffect returns the effect of the transaction statements that all SQL
// dialects share. words are the first words in upper case. blocks is true
// for a dialect with [sqlscan.Syntax.BlockBodies].
func baseTxEffect(words []string, blocks bool) (TxEffect, bool) {
	if len(words) == 0 {
		return TxNone, false
	}
	switch words[0] {
	case wordBegin:
		if !blocks || !beginsBlock(words) {
			return TxBegin, false
		}
	case wordStart:
		if len(words) > 1 && words[1] == wordTransaction {
			return TxBegin, false
		}
	case "COMMIT", wordEnd:
		if !slices.Contains(words, "PREPARED") {
			return TxCommit, chained(words)
		}
	case "ROLLBACK", "ABORT":
		switch {
		case slices.Contains(words, "PREPARED"):
		case slices.Contains(words, "TO"):
			return TxRollbackTo, false
		default:
			return TxRollback, chained(words)
		}
	case "SAVEPOINT":
		return TxSavepoint, false
	case "RELEASE":
		return TxRelease, false
	case "PREPARE":
		// PREPARE TRANSACTION of Postgres ends the transaction of the
		// session. In MySQL, a PREPARE with a FROM prepares a statement.
		if len(words) > 1 && words[1] == wordTransaction {
			return TxImplicitCommit, false
		}
	}
	return TxNone, false
}

// chained reports whether the words have AND CHAIN, not AND NO CHAIN. In
// MySQL, a RELEASE or NO RELEASE clause can follow the chain clause.
func chained(words []string) bool {
	for i := 0; i+1 < len(words); i++ {
		if words[i] == "AND" && words[i+1] == "CHAIN" {
			return true
		}
	}
	return false
}

// mysqlImplicitWords are the first words of the statements that commit the
// transaction in MySQL.
//
//nolint:gochecknoglobals // A read-only table.
var mysqlImplicitWords = [...]string{
	wordAlter, wordCreate, "DROP", "RENAME", "TRUNCATE", "GRANT", "REVOKE", "LOCK",
	"UNLOCK", "ANALYZE", "CHECK", "OPTIMIZE", "REPAIR", "FLUSH", "RESET", "CACHE",
	"INSTALL", "UNINSTALL", wordStart,
}

// mysqlImplicitCommit reports whether MySQL commits the transaction before the
// statement. A temporary table does not commit. A START other than START
// TRANSACTION, for example START REPLICA, commits. A SET that turns on the
// autocommit mode commits.
func mysqlImplicitCommit(h *SQLHead) bool {
	first := h.First()
	if sqlscan.WordIs(first, "SET") {
		// The assignment of the autocommit mode can follow many other
		// assignments, so read all words of the statement, not only the first
		// words.
		h.splitFirst()
		return setsAutocommit(sqlscan.Words(h.stmt, h.syn, len(h.stmt)))
	}
	for _, w := range mysqlImplicitWords {
		if !sqlscan.WordIs(first, w) {
			continue
		}
		ws := h.Words()
		if len(ws) > 1 && (ws[1] == "TEMPORARY" || (ws[0] == wordStart && ws[1] == wordTransaction)) {
			return false
		}
		return true
	}
	return false
}

// setsAutocommit reports whether the words of a SET statement turn on the
// autocommit mode of MySQL.
func setsAutocommit(words []string) bool {
	for i := 0; i+2 < len(words); i++ {
		if words[i] == "AUTOCOMMIT" && words[i+1] == "=" {
			switch words[i+2] {
			case "1", "ON", "TRUE":
				return true
			}
		}
	}
	return false
}
