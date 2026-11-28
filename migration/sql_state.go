package migration

import (
	"strings"

	"github.com/go-hypercube/go-hypercube/database"
)

// sqlState recognizes quoted strings/identifiers, dollar-quoted bodies and SQL
// comments. Only an unquoted semicolon ends a statement.
type sqlState struct {
	dialect        database.Dialect // Empty uses the quoting rules shared by the original parser APIs.
	quote          byte
	escapedLiteral bool
	dollar         string
	blockDepth     int
	lineComment    bool
}

// plain reports whether the scanner is outside quoted text and SQL comments.
func (s *sqlState) plain() bool {
	return s.quote == 0 && s.dollar == "" && s.blockDepth == 0 && !s.lineComment
}

// advance consumes SQL text at byte offset i and updates the scanner state.
// It returns the number of bytes consumed and whether an unquoted semicolon
// ended a statement. The caller must provide a valid offset and reset
// lineComment at each line boundary.
func (s *sqlState) advance(text string, i int) (int, bool) {
	c := text[i]
	rest := text[i:]
	if s.lineComment {
		return 1, false
	}
	if s.dollar != "" {
		if strings.HasPrefix(rest, s.dollar) {
			n := len(s.dollar)
			s.dollar = ""
			return n, false
		}
		return 1, false
	}
	if s.blockDepth > 0 {
		if strings.HasPrefix(rest, "/*") {
			s.blockDepth++
			return 2, false
		}
		if strings.HasPrefix(rest, "*/") {
			s.blockDepth--
			return 2, false
		}
		return 1, false
	}
	if s.quote != 0 {
		if s.escapedLiteral && c == '\\' && i+1 < len(text) {
			return 2, false
		}
		if c == s.quote {
			if i+1 < len(text) && text[i+1] == s.quote {
				return 2, false
			}
			s.quote = 0
			s.escapedLiteral = false
		}
		return 1, false
	}
	switch {
	case strings.HasPrefix(rest, "--"):
		s.lineComment = true
		return 2, false
	case strings.HasPrefix(rest, "/*"):
		s.blockDepth = 1
		return 2, false
	case c == '\'' || c == '"':
		s.quote = c
		s.escapedLiteral = s.dialect == database.MySQL ||
			c == '\'' && (s.dialect == "" || s.dialect == database.Postgres) && hasEscapeStringPrefix(text, i)
	case c == '`' && s.dialect != database.Postgres:
		s.quote = c
	case c == '[' && (s.dialect == "" || s.dialect == database.SQLite):
		s.quote = ']'
	case c == '$' && (s.dialect == "" || s.dialect == database.Postgres):
		if tag := dollarTag(rest); tag != "" {
			s.dollar = tag
			return len(tag), false
		}
	case c == ';':
		return 1, true
	}
	return 1, false
}

// hasEscapeStringPrefix reports whether the quote at i follows a standalone E.
func hasEscapeStringPrefix(text string, i int) bool {
	return i > 0 && (text[i-1] == 'E' || text[i-1] == 'e') && (i < 2 || !sqlIdentifierByte(text[i-2]))
}

// dollarTag returns the leading dollar-quote delimiter, or an empty string if
// text has no valid delimiter. The caller must supply text beginning with "$".
func dollarTag(text string) string {
	for i := 1; i < len(text); i++ {
		c := text[i]
		if c == '$' {
			return text[:i+1]
		}
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '_', i > 1 && c >= '0' && c <= '9':
		default:
			return ""
		}
	}
	return ""
}

// sqlIdentifierByte reports whether c is an ASCII letter, digit, or underscore
// that can be part of an SQL identifier.
func sqlIdentifierByte(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}
