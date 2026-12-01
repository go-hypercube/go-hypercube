package config

import (
	"fmt"
	"maps"
	"strings"
)

// parseDotenv expands assignments against effective bindings without serializing
// environment values as dotenv source. Inserted values are never parsed again.
// Syntax errors identify the line and reason, never the input or its values.
func parseDotenv(content string, environment map[string]string) (map[string]string, error) {
	values := make(map[string]string, len(environment))
	maps.Copy(values, environment)
	content = strings.ReplaceAll(content, "\r\n", "\n")
	line := 1
	for rest := content; strings.TrimSpace(rest) != ""; {
		statement, left := dotenvStatement(rest)
		key, value, err := dotenvAssignment(statement, values)
		if err != nil {
			return nil, fmt.Errorf("dotenv line %d: %w", line, err)
		}
		if key != "" {
			if _, overridden := environment[key]; !overridden {
				values[key] = value
			}
		}
		line += strings.Count(statement, "\n")
		rest = left
	}
	return values, nil
}

// dotenvAssignment supports export, = or : separators, quoted multiline values,
// and whitespace-delimited comments. Single-quoted values are literal; unquoted
// and double-quoted values expand variables from the effective bindings.
func dotenvAssignment(statement string, values map[string]string) (string, string, error) {
	statement = strings.TrimSpace(statement)
	if statement == "" || strings.HasPrefix(statement, "#") {
		return "", "", nil
	}
	if fields := strings.Fields(statement); len(fields) > 1 && fields[0] == "export" {
		statement = strings.TrimSpace(strings.TrimPrefix(statement, "export"))
	}
	sep := strings.IndexAny(statement, "=:")
	if sep < 0 {
		return "", "", fmt.Errorf("%w: assignment has no separator", ErrInvalidValue)
	}
	key := strings.TrimSpace(statement[:sep])
	if !validExpansionKey(key) {
		return "", "", fmt.Errorf("%w: invalid variable name", ErrInvalidValue)
	}
	raw := strings.TrimSpace(statement[sep+1:])
	if raw == "" {
		return key, "", nil
	}
	if raw[0] == '\'' || raw[0] == '"' {
		end := dotenvQuoteEnd(raw)
		if end < 0 {
			return "", "", fmt.Errorf("%w: unterminated quoted value", ErrInvalidValue)
		}
		tail := strings.TrimSpace(raw[end+1:])
		if tail != "" && !strings.HasPrefix(tail, "#") {
			return "", "", fmt.Errorf("%w: unexpected text after quoted value", ErrInvalidValue)
		}
		if raw[0] == '\'' {
			return key, raw[1:end], nil
		}
		return key, expandDotenvValue(raw[1:end], values, true), nil
	}
	for i := range len(raw) {
		if raw[i] == '#' && (i == 0 || raw[i-1] == ' ' || raw[i-1] == '\t') {
			raw = strings.TrimSpace(raw[:i])
			break
		}
	}
	return key, expandDotenvValue(raw, values, false), nil
}

// validExpansionKey accepts the variable-name characters supported by dotenv.
func validExpansionKey(key string) bool {
	if key == "" {
		return false
	}
	for _, c := range key {
		if (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' && c != '.' {
			return false
		}
	}
	return true
}

// dotenvQuoteEnd finds a closing quote, skipping escaped pairs. In particular,
// an even number of backslashes does not escape the closing quote.
func dotenvQuoteEnd(raw string) int {
	for i := 1; i < len(raw); i++ {
		if raw[i] == '\\' && i+1 < len(raw) {
			i++
		} else if raw[i] == raw[0] {
			return i
		}
	}
	return -1
}

// dotenvStatement separates assignments while keeping quoted multiline values.
func dotenvStatement(content string) (string, string) {
	lineEnd := strings.IndexByte(content, '\n')
	if lineEnd < 0 {
		return content, ""
	}
	first := strings.TrimSpace(content[:lineEnd])
	if first == "" || strings.HasPrefix(first, "#") {
		return content[:lineEnd+1], content[lineEnd+1:]
	}
	sep := strings.IndexAny(content[:lineEnd], "=:")
	if sep >= 0 {
		valueStart := sep + 1
		for valueStart < lineEnd && (content[valueStart] == ' ' || content[valueStart] == '\t') {
			valueStart++
		}
		if valueStart < lineEnd && (content[valueStart] == '\'' || content[valueStart] == '"') {
			end := dotenvQuoteEnd(content[valueStart:])
			if end < 0 {
				return content, ""
			}
			end += valueStart + 1
			next := strings.IndexByte(content[end:], '\n')
			if next < 0 {
				return content, ""
			}
			lineEnd = end + next
		}
	}
	return content[:lineEnd+1], content[lineEnd+1:]
}

// expandDotenvValue handles escapes and variable references in a single pass,
// copying substitutions literally even when they contain quotes, $ or backslashes.
func expandDotenvValue(raw string, values map[string]string, quoted bool) string {
	var result strings.Builder
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c == '\\' && i+1 < len(raw) && (quoted || raw[i+1] == '$') {
			i++
			c = raw[i]
			if quoted {
				switch c {
				case 'n':
					c = '\n'
				case 'r':
					c = '\r'
				case 't':
					c = '\t'
				}
			}
		} else if c == '$' {
			key, n := dotenvExpansion(raw[i+1:])
			if n > 0 {
				result.WriteString(values[key])
				i += n
				continue
			}
		}
		result.WriteByte(c)
	}
	return result.String()
}

func dotenvExpansion(rest string) (string, int) {
	if strings.HasPrefix(rest, "{") {
		end := strings.IndexByte(rest, '}')
		if end > 1 && validExpansionKey(rest[1:end]) {
			return rest[1:end], end + 1
		}
		return "", 0
	}
	n := 0
	for n < len(rest) && rest[n] != '.' && validExpansionKey(rest[n:n+1]) {
		n++
	}
	return rest[:n], n
}
