// Package pgdriver lets the app run against PostgreSQL using the exact same
// migrations and sqlc-generated queries written for SQLite. Rather than
// maintaining a second copy of the schema/queries (see the P2 plan decision:
// one compatible SQL source until the need for engine-specific SQL actually
// arises), it registers a database/sql driver that rewrites each statement
// on the fly before handing it to pgx:
//
//   - the handful of SQLite-only constructs actually in use (AUTOINCREMENT
//     primary keys, plain INTEGER columns, unixepoch()/strftime()) are
//     translated to their PostgreSQL equivalent, and
//   - `?` positional placeholders are renumbered to `$1, $2, ...`.
//
// This runs for both migration DDL (goose) and application queries (sqlc),
// since both ultimately execute through the same *sql.DB/*sql.Tx.
package pgdriver

import (
	"regexp"
	"strconv"
	"strings"
)

// DriverName is registered with database/sql; open Postgres connections
// through it (instead of "pgx") to get the SQL rewriting below.
const DriverName = "pgx-qmark"

var (
	autoIncrementRe = regexp.MustCompile(
		`(?i)INTEGER\s+PRIMARY\s+KEY\s+AUTOINCREMENT`,
	)
	integerRe       = regexp.MustCompile(`\bINTEGER\b`)
	blobRe          = regexp.MustCompile(`\bBLOB\b`)
	unixepochRe     = regexp.MustCompile(`(?i)unixepoch\(\)`)
	strftimeTodayRe = regexp.MustCompile(
		`(?i)strftime\('%s',\s*'now',\s*'start of day'\)`,
	)
	strftimeNowRe = regexp.MustCompile(
		`(?i)strftime\('%s',\s*'now'\)`,
	)
)

// RewriteSQL translates a single SQLite-flavored SQL statement into
// PostgreSQL-compatible SQL, renumbering `?` placeholders in the process.
func RewriteSQL(query string) string {
	// Preview slices must preserve SQLite NUL bytes without PostgreSQL bytea casts.
	if strings.HasPrefix(query, "-- name: ListDeploymentLogsBefore") ||
		strings.HasPrefix(query, "-- name: ListDeploymentLogPreviewsAfter") {
		for _, column := range []string{"line", "step_name", "step_state"} {
			query = strings.ReplaceAll(query,
				"substr(CAST("+column+" AS BLOB), 1,",
				"substr("+column+", 1,")
		}
	}
	if strings.Contains(strings.ToUpper(query), "INTEGER") {
		query = autoIncrementRe.ReplaceAllString(query, "BIGSERIAL PRIMARY KEY")
		query = integerRe.ReplaceAllString(query, "BIGINT")
	}
	if strings.Contains(strings.ToUpper(query), "BLOB") {
		query = blobRe.ReplaceAllString(query, "BYTEA")
	}
	if strings.HasPrefix(query, "-- name: ListVariablesByProjectPaginated") ||
		strings.HasPrefix(query, "-- name: UpdateVariable :") ||
		strings.HasPrefix(query, "-- name: UpdateVariableKeepValue :") {
		query = strings.ReplaceAll(query, "COLLATE BINARY", `COLLATE "C"`)
	}
	if strings.Contains(query, "unixepoch") {
		query = unixepochRe.ReplaceAllString(
			query,
			"extract(epoch from now())::bigint",
		)
	}
	if strings.Contains(query, "strftime") {
		query = strftimeTodayRe.ReplaceAllString(
			query,
			"extract(epoch from date_trunc('day', now()))::bigint",
		)
		query = strftimeNowRe.ReplaceAllString(
			query,
			"extract(epoch from now())::bigint",
		)
	}
	if strings.ContainsRune(query, '?') {
		query = rewritePlaceholders(query)
	}
	return query
}

// rewritePlaceholders renumbers SQLite placeholders to PostgreSQL
// placeholders, skipping `?` characters that appear inside single- or
// double-quoted literals and SQL comments. It preserves sqlc/SQLite numbered
// placeholders (`?1` -> `$1`) so repeated references keep pointing at the same
// arg.
func rewritePlaceholders(query string) string {
	var b strings.Builder
	b.Grow(len(query) + 8)
	n := 0
	for i := 0; i < len(query); i++ {
		c := query[i]
		switch {
		case c == '-' && i+1 < len(query) && query[i+1] == '-':
			i = copyDelimited(&b, query, i, "--", "\n")
		case c == '/' && i+1 < len(query) && query[i+1] == '*':
			i = copyDelimited(&b, query, i, "/*", "*/")
		case c == '\'':
			i = copyDelimited(&b, query, i, "'", "'")
		case c == '"':
			i = copyDelimited(&b, query, i, `"`, `"`)
		case c == '?':
			i, n = writePlaceholder(&b, query, i, n)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func copyDelimited(
	b *strings.Builder,
	query string,
	start int,
	openSeq, closeSeq string,
) int {
	b.WriteString(openSeq)
	rest := query[start+len(openSeq):]
	if idx := strings.Index(rest, closeSeq); idx >= 0 {
		end := idx + len(closeSeq)
		b.WriteString(rest[:end])
		return start + len(openSeq) + end - 1
	}
	b.WriteString(rest)
	return len(query) - 1
}

func writePlaceholder(
	b *strings.Builder,
	query string,
	offset, ordinal int,
) (int, int) {
	start := offset + 1
	end := start
	for end < len(query) && query[end] >= '0' && query[end] <= '9' {
		end++
	}
	if end > start {
		index, err := strconv.Atoi(query[start:end])
		if err == nil && index > 0 {
			b.WriteByte('$')
			b.WriteString(strconv.Itoa(index))
			return end - 1, max(ordinal, index)
		}
	}
	ordinal++
	b.WriteByte('$')
	b.WriteString(strconv.Itoa(ordinal))
	return offset, ordinal
}
