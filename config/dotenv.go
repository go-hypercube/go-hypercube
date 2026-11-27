package config

import (
	"fmt"
	"slices"
	"strings"

	"github.com/joho/godotenv"
)

// parseDotenv parses each assignment with the effective bindings available for
// expansion. Process values are never shadowed by dotenv declarations. The
// dotenv library still owns value syntax, escaping, comments and interpolation.
func parseDotenv(content string, environment map[string]string) (map[string]string, error) {
	values := make(map[string]string, len(environment))
	for key, value := range environment {
		values[key] = value
	}
	for rest := content; strings.TrimSpace(rest) != ""; {
		statement, left := dotenvStatement(rest)
		rest = left
		trimmed := strings.TrimSpace(statement)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		assignment := trimmed
		if fields := strings.Fields(assignment); len(fields) > 1 && fields[0] == "export" {
			assignment = strings.TrimSpace(strings.TrimPrefix(assignment, "export"))
		}
		sep := strings.IndexAny(assignment, "=:")
		if sep < 0 {
			return nil, fmt.Errorf("dotenv assignment has no separator")
		}
		key := strings.TrimSpace(assignment[:sep])
		// Encode bindings as literals; Marshal normalizes numeric strings such as
		// "001", so it cannot be used to build an interpolation context.
		keys := make([]string, 0, len(values))
		for name := range values {
			if validExpansionKey(name) {
				keys = append(keys, name)
			}
		}
		slices.Sort(keys)
		var prefix strings.Builder
		escape := strings.NewReplacer("\\", "\\\\", "\"", "\\\"", "\n", "\\n", "\r", "\\r", "$", "\\$")
		for _, name := range keys {
			fmt.Fprintf(&prefix, "%s=\"%s\"\n", name, escape.Replace(values[name]))
		}
		prefix.WriteString(statement)
		parsed, err := godotenv.Unmarshal(prefix.String())
		if err != nil {
			return nil, err
		}
		if _, overridden := environment[key]; !overridden {
			values[key] = parsed[key]
		}
	}
	return values, nil
}

// validExpansionKey reports whether key is nonempty and contains only ASCII
// letters, digits, underscores, or dots, making it usable in expansion bindings.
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

// dotenvStatement only finds assignment boundaries. Quoted values may span
// lines; the actual parsing and validation is delegated to godotenv.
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
	if sep < 0 {
		return content[:lineEnd+1], content[lineEnd+1:]
	}
	valueStart := sep + 1
	for valueStart < len(content) && (content[valueStart] == ' ' || content[valueStart] == '\t') {
		valueStart++
	}
	if valueStart >= len(content) || (content[valueStart] != '\'' && content[valueStart] != '"') {
		return content[:lineEnd+1], content[lineEnd+1:]
	}
	quote := content[valueStart]
	for i := valueStart + 1; i < len(content); i++ {
		if content[i] == quote && content[i-1] != '\\' {
			end := strings.IndexByte(content[i+1:], '\n')
			if end < 0 {
				return content, ""
			}
			end += i + 2
			return content[:end], content[end:]
		}
	}
	return content, ""
}
