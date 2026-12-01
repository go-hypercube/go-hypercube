package migration

import (
	"fmt"
	"strings"

	"github.com/go-hypercube/go-hypercube/database"
)

// ParseRawMigration parses the contents of a migration file into a Migration.
//
// A migration must contain two sections:
//
//	-- +migrate up
//
//	<SQL statements to apply the migration>
//
//	-- +migrate down
//
//	<SQL statements to revert the migration>
//
// The "up" and "down" markers are case-insensitive and must appear alone on
// their own line. Leading and trailing whitespace around the markers is
// ignored.
//
// Each section is further split into individual SQL statements using
// semicolons. For SQL that contains semicolons internally, such as PostgreSQL
// functions, procedures, or triggers, the statements must be wrapped with:
//
//	-- +migrate StatementBegin
//	...
//	-- +migrate StatementEnd
//
// Everything between StatementBegin and StatementEnd is kept as a single
// statement, regardless of the number of semicolons it contains.
//
// For example:
//
//	-- +migrate up
//
//	CREATE TABLE users (
//	    id BIGSERIAL PRIMARY KEY,
//	    name TEXT NOT NULL
//	);
//
//	CREATE INDEX users_name_idx ON users(name);
//
//	-- +migrate down
//
//	DROP INDEX users_name_idx;
//	DROP TABLE users;
//
// A function containing internal semicolons should instead be written as:
//
//	-- +migrate up
//
//	-- +migrate StatementBegin
//	CREATE FUNCTION update_timestamp()
//	RETURNS TRIGGER AS $$
//	BEGIN
//	    NEW.updated_at = NOW();
//	    RETURN NEW;
//	END;
//	$$ LANGUAGE plpgsql;
//	-- +migrate StatementEnd
//
//	-- +migrate down
//
//	-- +migrate StatementBegin
//	DROP FUNCTION update_timestamp();
//	-- +migrate StatementEnd
//
// Returns a Migration containing the migration name and the parsed "up" and
// "down" SQL statements.
//
// Returns an error when the migration does not contain a valid "up" or "down"
// section, or when the migration content cannot be parsed.
// The dialect is required and selects the database's default quoting rules.
func ParseRawMigration(migrationName, content string, dialect database.Dialect) (*Migration, error) {
	if err := dialect.Validate(); err != nil {
		return nil, fmt.Errorf("parse migration %q: %w", migrationName, err)
	}
	up, down, err := splitUpDown(content, dialect)
	if err != nil {
		return nil, fmt.Errorf("parse migration: %w in %q", err, migrationName)
	}
	return &Migration{
		MigrationName: migrationName,
		Up:            up,
		Down:          down,
	}, nil
}

// splitUpDown parses migration sections into Up and Down statements, recognizing
// section markers only outside SQL quotes, comments, and explicit statement blocks.
// It rejects duplicate or empty sections and unbalanced quotes, comments, or blocks.
func splitUpDown(content string, dialect database.Dialect) (up, down []string, err error) {
	const markerUp = "-- +migrate up"
	const markerDown = "-- +migrate down"
	var buf strings.Builder
	var section string
	state := sqlState{dialect: dialect}
	inBlock := false
	seen := make(map[string]bool)
	flush := func() error {
		if section == "" {
			buf.Reset()
			return nil
		}
		statements, err := splitStatements(buf.String(), dialect)
		if err != nil {
			return err
		}
		if section == "up" {
			up = statements
		} else {
			down = statements
		}
		buf.Reset()
		return nil
	}
	for line := range strings.SplitAfterSeq(content, "\n") {
		trimmed := strings.ToLower(strings.TrimSpace(line))
		if state.plain() {
			if !inBlock && (trimmed == markerUp || trimmed == markerDown) {
				next := strings.TrimPrefix(trimmed, "-- +migrate ")
				if seen[next] {
					return nil, nil, fmt.Errorf("duplicate %q section", trimmed)
				}
				if err := flush(); err != nil {
					return nil, nil, err
				}
				seen[next] = true
				section = next
				state = sqlState{dialect: dialect}
				continue
			}
		}
		if section != "" && state.plain() {
			switch trimmed {
			case "-- +migrate statementbegin":
				if inBlock {
					return nil, nil, fmt.Errorf("nested StatementBegin")
				}
				inBlock = true
				state = sqlState{dialect: dialect}
			case "-- +migrate statementend":
				if !inBlock {
					return nil, nil, fmt.Errorf("StatementEnd without StatementBegin")
				}
				inBlock = false
				state = sqlState{dialect: dialect}
			}
		}
		if section != "" {
			buf.WriteString(line)
		}
		for i := 0; i < len(line); {
			// Preamble prose is not SQL, but comments must still hide markers.
			// Reuse the SQL scanner for comments without interpreting prose quotes.
			rest := line[i:]
			n := 1
			if section != "" || state.blockDepth > 0 || strings.HasPrefix(rest, "/*") || state.startsLineComment(rest) {
				n, _ = state.advance(rest)
			}
			i += n
		}
	}
	if inBlock {
		return nil, nil, fmt.Errorf("unterminated StatementBegin")
	}
	if !state.plain() {
		return nil, nil, fmt.Errorf("unterminated SQL quote or comment")
	}
	if err := flush(); err != nil {
		return nil, nil, err
	}
	if len(up) == 0 {
		return nil, nil, fmt.Errorf("missing %q section", markerUp)
	}
	if len(down) == 0 {
		return nil, nil, fmt.Errorf("missing %q section", markerDown)
	}
	return up, down, nil
}

// splitStatements keeps semicolons inside quoted values, comments and explicit
// statement blocks. Unbalanced blocks or quoted text are rejected.
func splitStatements(section string, dialect database.Dialect) ([]string, error) {
	var statements []string
	var buf strings.Builder
	state := sqlState{dialect: dialect}
	inBlock, hasSQL := false, false
	flush := func() {
		if hasSQL {
			statements = append(statements, strings.TrimSpace(buf.String()))
		}
		buf.Reset()
		hasSQL = false
	}
	for line := range strings.SplitAfterSeq(section, "\n") {
		trimmed := strings.ToLower(strings.TrimSpace(line))
		if state.plain() {
			switch trimmed {
			case "-- +migrate statementbegin":
				if inBlock {
					return nil, fmt.Errorf("nested StatementBegin")
				}
				flush()
				inBlock = true
				state = sqlState{dialect: dialect}
				continue
			case "-- +migrate statementend":
				if !inBlock {
					return nil, fmt.Errorf("StatementEnd without StatementBegin")
				}
				inBlock = false
				state = sqlState{dialect: dialect}
				flush()
				continue
			}
		}
		for i := 0; i < len(line); {
			n, token := state.advance(line[i:])
			if token == sqlContent {
				hasSQL = true
			}
			buf.WriteString(line[i : i+n])
			i += n
			if token == sqlDelimiter && !inBlock {
				flush()
			}
		}
	}
	if inBlock {
		return nil, fmt.Errorf("unterminated StatementBegin")
	}
	if !state.plain() {
		return nil, fmt.Errorf("unterminated SQL quote or comment")
	}
	flush()
	return statements, nil
}
