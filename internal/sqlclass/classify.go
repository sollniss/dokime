package sqlclass

import (
	"strings"

	"github.com/sollniss/dokime/statement/sqlscan"
)

// Kind is the kind of a statement.
type Kind string

const (
	Read  Kind = "read"
	Write Kind = "write"
	Tx    Kind = "tx"
	DDL   Kind = "ddl"
	Other Kind = "other"
)

// Result is the verb, the kind, and the tables of a statement.
type Result struct {
	// Verb is the first keyword of the main statement in upper case, for
	// example "SELECT". For a statement with a WITH clause, Verb is the
	// keyword after the clause.
	Verb string
	Kind Kind
	// Targets are the tables of the statement. The first target is the main
	// table: the table that an INSERT, UPDATE, or DELETE writes, or the first
	// table of a SELECT. An unquoted name is in lower case. A quoted name
	// keeps its case.
	Targets []string
}

const (
	verbUpdate = "update"
	verbCopy   = "copy"
)

var verbKinds = map[string]Kind{ //nolint:gochecknoglobals // A read-only table.
	"select": Read, "values": Read, "table": Read, "show": Read, "describe": Read, "desc": Read,
	"insert": Write, verbUpdate: Write, "delete": Write, "merge": Write, "upsert": Write,
	"replace": Write, "truncate": Write, verbCopy: Write, "load": Write,
	"begin": Tx, "start": Tx, "commit": Tx, "rollback": Tx, "savepoint": Tx,
	"release": Tx, "end": Tx, "abort": Tx,
	"create": DDL, "alter": DDL, "drop": DDL, "comment": DDL, "grant": DDL,
	"revoke": DDL, "rename": DDL,
}

// keywords are the words that cannot be a table name or a function name.
var keywords = setOf( //nolint:gochecknoglobals // A read-only table.
	"select", "from", "where", "group", "order", "having", "limit", "offset", "join",
	"inner", "left", "right", "full", "outer", "cross", "natural", "on", "using", "set",
	"values", "returning", "union", "intersect", "except", "window", "for", "into", "as",
	"and", "or", "not", "in", "exists", "case", "when", "then", "else", "end", "is",
	"null", "like", "ilike", "similar", "between", "distinct", "all", "any", "some",
	"with", "recursive", "update", "delete", "insert", "merge", "matched", "do",
	"conflict", "nothing", "default", "lateral", "only", "table", "if", "by", "asc",
	"desc", "fetch", "first", "next", "rows", "row", "partition", "over", "filter",
	"within", "array", "true", "false", "interval", "cast", "collate", "escape", "lock",
	"share", "nowait", "skip", "locked", "of", "tablesample", "straight_join", "use",
	"force", "ignore", "low_priority", "high_priority", "delayed", "quick", "to",
	"materialized", "replace", "truncate", "copy", "create", "drop", "alter", "index",
	"unique", "primary", "key", "references", "check", "constraint", "foreign",
	"outfile", "dumpfile",
)

// writeVerbs are the verbs that start a statement that writes, also in a
// subquery or a WITH clause.
var writeVerbs = setOf("insert", verbUpdate, "delete", "merge") //nolint:gochecknoglobals // A read-only table.

// skipBeforeRef are the words between a keyword and the table name.
// Examples are the word ONLY after FROM, and the words EXISTS and NOT after
// TABLE.
var skipBeforeRef = setOf( //nolint:gochecknoglobals // A read-only table.
	"only", "lateral", "table", "if", "not", "exists", "ignore", "low_priority",
	"quick", "delayed", "high_priority",
)

// endsRefList are the words that end a list of tables after FROM, UPDATE, or
// TABLE, so a later comma does not start a new table.
//
// The words JOIN, ON, and USING do not end the list. After a JOIN and its
// condition, a comma starts the next table. DELETE ... USING has a list of
// tables.
var endsRefList = setOf( //nolint:gochecknoglobals // A read-only table.
	"where", "group", "order", "having", "limit", "offset", "set",
	"returning", "union", "intersect", "except", "window", "for", "into", "values",
	"select", "fetch",
)

func setOf(words ...string) map[string]bool {
	m := make(map[string]bool, len(words))
	for _, w := range words {
		m[w] = true
	}
	return m
}

// Classify returns the verb, the kind, and the tables of the SQL text, with the
// token rules of syn. If the
// text has 2 or more statements, the verb is the verb of the first statement.
// If any statement writes, the kind is Write. Else, if any statement changes
// the schema, the kind is DDL. Else, the kind is the kind of the first
// statement.
func Classify(sql string, syn sqlscan.Syntax) Result {
	var out Result
	seen := map[string]bool{}
	for i, part := range splitStatements(lex(sql, syn)) {
		r := classifyOne(part)
		if i == 0 {
			out.Verb, out.Kind = r.Verb, r.Kind
		}
		switch {
		case r.Kind == Write:
			out.Kind = Write
		case r.Kind == DDL && out.Kind != Write:
			out.Kind = DDL
		}
		for _, t := range r.Targets {
			if !seen[t] {
				seen[t] = true
				out.Targets = append(out.Targets, t)
			}
		}
	}
	if out.Kind == "" {
		out.Kind = Other
	}
	return out
}

// splitStatements splits the tokens at each semicolon outside parentheses.
func splitStatements(toks []token) [][]token {
	var parts [][]token
	depth, start := 0, 0
	for i, t := range toks {
		switch {
		case t.isPunct("("):
			depth++
		case t.isPunct(")"):
			depth = max(depth-1, 0)
		case t.isPunct(";") && depth == 0:
			if i > start {
				parts = append(parts, toks[start:i])
			}
			start = i + 1
		}
	}
	if start < len(toks) {
		parts = append(parts, toks[start:])
	}
	return parts
}

// ref is a table name that the statement uses.
type ref struct {
	name string
	// main is true if the name is in the main statement, not in a
	// subquery or a WITH clause.
	main bool
}

type classifier struct {
	toks []token
	// mainVerb is the index of the verb of the main statement.
	mainVerb int
	// cteNames are the names that the WITH clause defines. They are not
	// tables.
	cteNames map[string]bool
	refs     []ref
	// writes is true if a subquery or a WITH clause writes.
	writes bool
}

func classifyOne(toks []token) Result {
	c := &classifier{toks: toks, mainVerb: -1, cteNames: map[string]bool{}}
	c.findMainVerb()
	if c.mainVerb < 0 {
		return Result{Kind: Other}
	}
	verb := toks[c.mainVerb].text
	kind, ok := verbKinds[verb]
	if !ok {
		kind = Other
	}
	if verb == verbCopy && c.hasWordAtDepth0("to") {
		kind = Read
	}
	if verb == "explain" {
		// The tables are the tables of the explained statement.
		kind, c.mainVerb = c.explainKind()
	}
	c.scanRefs()
	if verb == "select" && c.selectsInto() {
		// SELECT ... INTO creates a table, as CREATE TABLE ... AS does.
		kind = DDL
	}
	if c.writes && kind == Read {
		kind = Write
	}
	return Result{Verb: strings.ToUpper(verb), Kind: kind, Targets: c.targets()}
}

// findMainVerb finds the verb of the main statement. For a WITH clause, it
// also collects the names that the clause defines.
func (c *classifier) findMainVerb() {
	first := -1
	for i, t := range c.toks {
		if t.kind == tokWord {
			first = i
			break
		}
	}
	if first < 0 {
		return
	}
	if !c.toks[first].isWord("with") {
		c.mainVerb = first
		return
	}
	c.mainVerb = c.collectWith(first)
}

// collectWith collects the names that the WITH clause at i defines. The
// clause can be in a subquery. collectWith returns the index of the verb after
// the clause, or -1.
func (c *classifier) collectWith(i int) int {
	depth := 0
	expectName := true
	for i++; i < len(c.toks); i++ {
		t := c.toks[i]
		switch {
		case t.isPunct("("):
			depth++
		case t.isPunct(")"):
			if depth == 0 {
				// The subquery of the clause ends without a verb.
				return -1
			}
			depth--
		case depth > 0:
		case t.isPunct(","):
			expectName = true
		case t.isWord("recursive"):
		case expectName && (t.kind == tokWord || t.kind == tokIdent):
			c.cteNames[t.text] = true
			expectName = false
		case t.kind == tokWord && verbKinds[t.text] != "":
			return i
		}
	}
	return -1
}

// explainKind returns the kind of an EXPLAIN and the index of the verb of the
// explained statement. With the option ANALYZE, Postgres runs the statement.
// The result then has the kind of the statement. Without ANALYZE, Postgres
// runs nothing.
func (c *classifier) explainKind() (Kind, int) {
	analyze := false
	depth := 0
	for i := c.mainVerb + 1; i < len(c.toks); i++ {
		t := c.toks[i]
		switch {
		case t.isPunct("("):
			depth++
		case t.isPunct(")"):
			depth = max(depth-1, 0)
		case t.isWord("analyze") || t.isWord("analyse"):
			// The option list can turn the option off, as in ANALYZE false.
			off := i+1 < len(c.toks) && (c.toks[i+1].isWord("false") || c.toks[i+1].isWord("off"))
			analyze = !off
		case depth == 0 && t.kind == tokWord && verbKinds[t.text] != "":
			if !analyze {
				return Other, i
			}
			return verbKinds[t.text], i
		}
	}
	return Other, c.mainVerb
}

func (c *classifier) hasWordAtDepth0(word string) bool {
	depth := 0
	for _, t := range c.toks {
		switch {
		case t.isPunct("("):
			depth++
		case t.isPunct(")"):
			depth = max(depth-1, 0)
		case depth == 0 && t.isWord(word):
			return true
		}
	}
	return false
}

// scanRefs reads the tokens once and collects the table names. A table name
// comes after these tokens:
//
//   - the words FROM, JOIN, INTO, USING, and TABLE
//   - a comma in a list of tables
//   - the verb of an UPDATE, a TRUNCATE, a COPY, or a LOCK
//
// The words inside the parentheses of a function call are not a part of the
// search, so "EXTRACT(YEAR FROM ts)" has no table.
func (c *classifier) scanRefs() {
	s := &refScanner{c: c, refList: map[int]bool{}, stmtStart: true}
	for i := 0; i < len(c.toks); {
		i = s.step(i)
	}
}

type refScanner struct {
	c *classifier
	// parens holds 1 entry for each open parenthesis: true for the
	// parentheses of a function call.
	parens []bool
	// refList holds the depths with an open list of tables.
	refList   map[int]bool
	expectRef bool
	// columnsAfterRef is true if a parenthesis after the expected name starts
	// a list of columns, as after INTO in an INSERT. After FROM or JOIN, a
	// parenthesis after the name is a function call, as in
	// "FROM generate_series(1, 3)".
	columnsAfterRef bool
	// stmtStart is true if the next token starts a statement or a subquery.
	stmtStart bool
}

func (s *refScanner) step(i int) int {
	t := s.c.toks[i]
	atStart := s.stmtStart
	s.stmtStart = false
	if t.kind == tokPunct {
		s.punct(i, t)
		return i + 1
	}
	depth := len(s.parens)
	if depth > 0 && s.parens[depth-1] {
		return i + 1
	}
	if s.expectRef {
		if next, ok := s.ref(i, t, depth); ok {
			return next
		}
	}
	if t.kind == tokWord {
		s.word(i, t, depth, atStart || i == s.c.mainVerb)
	}
	return i + 1
}

func (s *refScanner) punct(i int, t token) {
	depth := len(s.parens)
	switch t.text {
	case "(":
		s.parens = append(s.parens, s.c.isCall(i))
		s.stmtStart = true
		s.expectRef = false
	case ")":
		if depth > 0 {
			delete(s.refList, depth)
			s.parens = s.parens[:depth-1]
		}
		s.expectRef = false
	case ",":
		s.expectRef = s.refList[depth]
	default:
		s.expectRef = false
	}
}

// ref reads the expected table name at i. It returns false if the token is
// not a name.
func (s *refScanner) ref(i int, t token, depth int) (int, bool) {
	if t.kind == tokWord && (skipBeforeRef[t.text] || s.c.tableOption(i)) {
		return i + 1, true
	}
	s.expectRef = false
	name, next, ok := s.c.readRef(i)
	if !ok {
		return i, false
	}
	toks := s.c.toks
	if s.columnsAfterRef || next >= len(toks) || !toks[next].isPunct("(") {
		s.c.refs = append(s.c.refs, ref{name: name, main: depth == 0 && i > s.c.mainVerb})
	}
	return next, true
}

// word handles a word that is not a table name. If the word starts a
// statement or a subquery, isStart is true.
func (s *refScanner) word(i int, t token, depth int, isStart bool) {
	if endsRefList[t.text] {
		delete(s.refList, depth)
	}
	if isStart && depth > 0 && writeVerbs[t.text] {
		s.c.writes = true
	}
	s.columnsAfterRef = false
	switch t.text {
	case "from":
		// The FROM of "COPY t FROM STDIN" and of "IS DISTINCT FROM" does not
		// come before a table.
		if (i > 0 && s.c.toks[i-1].isWord("distinct")) || s.c.toks[s.c.mainVerb].isWord(verbCopy) {
			return
		}
		s.expectRef = true
		s.refList[depth] = true
	case "join", "straight_join":
		s.expectRef = true
	case "using":
		// After a JOIN, a parenthesis after USING holds columns. After
		// DELETE FROM, the tables after USING form a list.
		s.expectRef = true
		s.refList[depth] = true
	case "into":
		s.expectRef = true
		s.columnsAfterRef = true
	case "table":
		s.expectRef = true
		s.columnsAfterRef = true
		s.refList[depth] = true
	case verbUpdate:
		if isStart {
			s.expectRef = true
			s.refList[depth] = true
		}
	case verbCopy:
		// After the table of a COPY, a parenthesis holds columns.
		s.expectRef = isStart
		s.columnsAfterRef = isStart
	case "with":
		// A WITH clause in a subquery, or in the query of an INSERT, defines
		// names that are not tables.
		if (isStart && depth > 0) || (depth == 0 && i > s.c.mainVerb && s.c.startsWith(i)) {
			s.c.collectWith(i)
		}
	case "truncate", "lock":
		s.expectRef = isStart
		if isStart {
			s.refList[depth] = true
		}
	}
}

// isCall reports whether the parenthesis at i opens the arguments of a
// function call. Then the token before it is a name that is not a keyword.
func (c *classifier) isCall(i int) bool {
	if i == 0 {
		return false
	}
	prev := c.toks[i-1]
	if prev.kind == tokIdent {
		return true
	}
	return prev.kind == tokWord && !keywords[prev.text] && verbKinds[prev.text] == ""
}

// readRef reads a name at i. The name can have a schema. Its parts can be in
// quotes. readRef returns the name and the index of the token after it.
func (c *classifier) readRef(i int) (string, int, bool) {
	if !c.isName(i) {
		return "", i, false
	}
	parts := []string{c.toks[i].text}
	j := i + 1
	for j+1 < len(c.toks) && c.toks[j].isPunct(".") && c.isName(j+1) {
		parts = append(parts, c.toks[j+1].text)
		j += 2
	}
	return strings.Join(parts, "."), j, true
}

func (c *classifier) isName(i int) bool {
	t := c.toks[i]
	return t.kind == tokIdent || (t.kind == tokWord && !keywords[t.text])
}

// targets returns the table names without the names of the WITH clause. The
// first name of the main statement comes first.
func (c *classifier) targets() []string {
	var out []string
	seen := map[string]bool{}
	add := func(r ref) {
		if c.cteNames[r.name] || seen[r.name] {
			return
		}
		seen[r.name] = true
		out = append(out, r.name)
	}
	for _, r := range c.refs {
		if r.main && !c.cteNames[r.name] {
			add(r)
			break
		}
	}
	for _, r := range c.refs {
		add(r)
	}
	return out
}

// selectsInto reports whether the main SELECT has an INTO with a table, as in
// the SELECT ... INTO of Postgres. The INTO of MySQL writes into a variable,
// as in INTO @v, or into a file, as in INTO OUTFILE. It does not write into a
// table.
func (c *classifier) selectsInto() bool {
	depth := 0
	for i := c.mainVerb + 1; i < len(c.toks); i++ {
		t := c.toks[i]
		switch {
		case t.isPunct("("):
			depth++
		case t.isPunct(")"):
			depth = max(depth-1, 0)
		case depth > 0 || !t.isWord("into"):
		default:
			j := i + 1
			for j < len(c.toks) && (c.toks[j].isWord("temp") || c.toks[j].isWord("temporary") ||
				c.toks[j].isWord("unlogged") || c.toks[j].isWord("table")) {
				j++
			}
			if j >= len(c.toks) || c.toks[j].isWord("outfile") || c.toks[j].isWord("dumpfile") {
				return false
			}
			return c.isName(j)
		}
	}
	return false
}

// tableOption reports whether the word at i is an option of the new table of
// SELECT ... INTO, as in SELECT * INTO TEMP t FROM s. A table with the name
// of the option, as in INSERT INTO temp VALUES (1), has no name after it.
func (c *classifier) tableOption(i int) bool {
	t := c.toks[i]
	if !t.isWord("temp") && !t.isWord("temporary") && !t.isWord("unlogged") {
		return false
	}
	if i == 0 || !c.toks[i-1].isWord("into") || i+1 >= len(c.toks) {
		return false
	}
	return c.isName(i+1) || c.toks[i+1].isWord("table")
}

// startsWith reports whether the WITH at i starts a WITH clause. In a WITH
// clause, a name with AS or with a list of columns follows the WITH, as in
// WITH x AS (...). Other uses of WITH, for example WITH TIME ZONE or WITH GRANT
// OPTION, do not start a WITH clause.
func (c *classifier) startsWith(i int) bool {
	j := i + 1
	if j < len(c.toks) && c.toks[j].isWord("recursive") {
		j++
	}
	if j+1 >= len(c.toks) || !c.isName(j) {
		return false
	}
	return c.toks[j+1].isWord("as") || c.toks[j+1].isPunct("(")
}
