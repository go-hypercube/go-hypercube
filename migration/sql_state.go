package migration

import (
	"strings"

	"github.com/go-hypercube/go-hypercube/database"
)

type sqlToken uint8

const (
	sqlTrivia sqlToken = iota
	sqlContent
	sqlDelimiter
)

// sqlState recognizes quoted strings, identifiers and comments across lines.
type sqlState struct {
	dialect        database.Dialect
	quote          byte
	escapedLiteral bool
	continueEscape bool
	dollar         string
	blockDepth     int
}

func (s *sqlState) plain() bool {
	return s.quote == 0 && s.dollar == "" && s.blockDepth == 0
}

func (s *sqlState) postgresQuotes() bool {
	return s.dialect == database.Postgres
}

// advance consumes a nonempty suffix of the current line (including its line
// ending). Quoted tokens count as SQL from their opening delimiter onwards.
func (s *sqlState) advance(rest string) (int, sqlToken) {
	c := rest[0]
	if s.dollar != "" {
		if strings.HasPrefix(rest, s.dollar) {
			n := len(s.dollar)
			s.dollar = ""
			return n, sqlContent
		}
		return 1, sqlContent
	}
	if s.blockDepth > 0 {
		if s.postgresQuotes() && strings.HasPrefix(rest, "/*") {
			s.blockDepth++
			return 2, sqlTrivia
		}
		if strings.HasPrefix(rest, "*/") {
			s.blockDepth--
			return 2, sqlTrivia
		}
		return 1, sqlTrivia
	}
	if s.quote != 0 {
		if s.escapedLiteral && c == '\\' && len(rest) > 1 {
			return 2, sqlContent
		}
		if c == s.quote {
			if len(rest) > 1 && rest[1] == s.quote {
				return 2, sqlContent
			}
			s.quote = 0
		}
		return 1, sqlContent
	}

	switch c {
	case '\r', '\n':
		// PostgreSQL continues an E string through whitespace containing a
		// newline. Line comments are allowed in that whitespace.
		s.continueEscape = s.escapedLiteral && s.postgresQuotes()
		return 1, sqlTrivia
	case ' ', '\t', '\f', '\v':
		return 1, sqlTrivia
	}
	if s.startsLineComment(rest) {
		end := strings.IndexByte(rest, '\n')
		if s.postgresQuotes() {
			end = strings.IndexAny(rest, "\r\n")
		}
		if end < 0 {
			end = len(rest)
		}
		return end, sqlTrivia
	}

	continued := s.continueEscape
	s.continueEscape = false
	s.escapedLiteral = false
	switch {
	case strings.HasPrefix(rest, "/*"):
		s.blockDepth = 1
		if s.dialect == database.MySQL && strings.HasPrefix(rest, "/*!") {
			return 2, sqlContent
		}
		return 2, sqlTrivia
	case c == '\'' || c == '"':
		s.quote = c
		s.escapedLiteral = s.dialect == database.MySQL || c == '\'' && continued
	case c == '`' && (s.dialect == database.MySQL || s.dialect == database.SQLite):
		s.quote = c
	case c == '[' && s.dialect == database.SQLite:
		s.quote = ']'
	case s.postgresQuotes() && pgIdentifierStart(c):
		if (c == 'E' || c == 'e') && len(rest) > 1 && rest[1] == '\'' {
			s.quote = '\''
			s.escapedLiteral = true
			return 2, sqlContent
		}
		// Consume the whole identifier, including any embedded dollar signs.
		i := 1
		for i < len(rest) && (pgTagByte(rest[i]) || rest[i] == '$') {
			i++
		}
		return i, sqlContent
	case c == '$' && s.postgresQuotes():
		if tag := dollarTag(rest); tag != "" {
			s.dollar = tag
			return len(tag), sqlContent
		}
	case c == ';':
		return 1, sqlDelimiter
	}
	return 1, sqlContent
}

func (s *sqlState) startsLineComment(rest string) bool {
	if s.dialect != database.MySQL {
		return strings.HasPrefix(rest, "--")
	}
	return rest[0] == '#' || strings.HasPrefix(rest, "--") &&
		(len(rest) == 2 || rest[2] <= ' ' || rest[2] == 0x7f)
}

// PostgreSQL scans high-bit bytes as identifier characters in the server encoding.
func pgIdentifierStart(c byte) bool {
	return c >= 0x80 || c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func pgTagByte(c byte) bool {
	return pgIdentifierStart(c) || c >= '0' && c <= '9'
}

// dollarTag returns the opening delimiter at rest[0], which must be '$'.
func dollarTag(rest string) string {
	if len(rest) < 2 || rest[1] != '$' && !pgIdentifierStart(rest[1]) {
		return ""
	}
	i := 1
	for i < len(rest) && pgTagByte(rest[i]) {
		i++
	}
	if i < len(rest) && rest[i] == '$' {
		return rest[:i+1]
	}
	return ""
}
