package sqlstore

import (
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/sollniss/dokime/statement/sqlscan"
)

// rootSuspects holds the statements that can end the root transaction without
// a transaction statement in their SQL text. The failure of [markRoot] names
// these statements. rootSuspects holds 2 kinds of statements:
//
//   - A statement with an effect on the transaction that the SQL text does
//     not show. A procedure can commit the transaction.
//   - A statement that failed. After some errors, the database ends the
//     transaction.
//
// Any goroutine can use a rootSuspects.
type rootSuspects struct {
	syn sqlscan.Syntax

	mu sync.Mutex
	// hidden and failed hold the first statements of each kind. The first
	// statements can end the transaction. Each later statement then runs
	// without the transaction.
	hidden, failed []string
	// moreHidden and moreFailed count the statements after the first ones.
	moreHidden, moreFailed int
}

// maxSuspects is the number of the statements of each kind that a
// [rootSuspects] holds.
const maxSuspects = 5

// maxSuspectText is the length in bytes of the text of a statement in the
// failure.
const maxSuspectText = 200

// procedureCallWords are the first words of the statements that call a
// procedure. The list also has the word of MySQL that runs a prepared
// statement, because a prepared statement can be a COMMIT.
//
//nolint:gochecknoglobals // A read-only table.
var procedureCallWords = [...]string{"CALL", "EXEC", "EXECUTE"}

// observe records a statement that ran on the root transaction. It is the
// function of [txwrap.ObserveStatements].
func (r *rootSuspects) observe(query string, err error) {
	hidden := hidesEffect(query, r.syn)
	if !hidden && err == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if hidden {
		addSuspect(&r.hidden, &r.moreHidden, shortStatement(query))
	}
	if err != nil {
		addSuspect(&r.failed, &r.moreFailed, shortStatement(query)+"\n    error: "+err.Error())
	}
}

// hidesEffect reports whether the store cannot read the effect of the
// statement on the transaction. That is the case for the call of a procedure.
// It is also the case for a text with a comment that starts with "/*!",
// because MySQL runs the text of such a comment.
func hidesEffect(query string, syn sqlscan.Syntax) bool {
	if strings.Contains(query, "/*!") {
		return true
	}
	first := sqlscan.FirstWord(query, syn)
	for _, w := range procedureCallWords {
		if sqlscan.WordIs(first, w) {
			return true
		}
	}
	return false
}

// addSuspect adds the text to list. A full list counts the text in more.
func addSuspect(list *[]string, more *int, text string) {
	if len(*list) < maxSuspects {
		*list = append(*list, text)
		return
	}
	*more++
}

// shortStatement returns the text of the statement on 1 line, with at most
// maxSuspectText bytes.
func shortStatement(query string) string {
	text := strings.Join(strings.Fields(query), " ")
	if len(text) <= maxSuspectText {
		return text
	}
	end := maxSuspectText
	for end > 0 && !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end] + "…"
}

// describe returns the part of the failure of [markRoot] that names the
// statements.
func (r *rootSuspects) describe() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.hidden) == 0 && len(r.failed) == 0 {
		return "\n\nThe test called no procedure, and no statement of the test failed. So a " +
			"transaction statement probably ended the transaction. The store did not find that " +
			"statement in the SQL text."
	}
	var b strings.Builder
	writeSuspects(&b, "\n\nThese statements can end the transaction, but their SQL text does not "+
		"show it. A procedure can commit. MySQL runs the text in a /*! comment:", r.hidden, r.moreHidden)
	writeSuspects(&b, "\n\nThese statements failed. After some errors, the database ends the "+
		"transaction, for example MySQL after a deadlock:", r.failed, r.moreFailed)
	return b.String()
}

// writeSuspects writes the title and the list to b. Without statements in
// the list, it writes nothing.
func writeSuspects(b *strings.Builder, title string, list []string, more int) {
	if len(list) == 0 {
		return
	}
	b.WriteString(title)
	for _, s := range list {
		b.WriteString("\n  ")
		b.WriteString(s)
	}
	if more > 0 {
		b.WriteString("\n  and ")
		b.WriteString(strconv.Itoa(more))
		b.WriteString(" more")
	}
}
