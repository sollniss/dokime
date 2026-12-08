// Package sqlclass finds the verb, the kind, and the tables of a SQL
// statement. It does not parse SQL. It reads the tokens of the statement and
// uses the keywords that most dialects share. The result is therefore correct
// for the usual statements of an application, but it is not an exact parse.
package sqlclass
