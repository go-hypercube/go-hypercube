package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDotenvEnvironmentValuesStayLiteral(t *testing.T) {
	for _, value := range []string{
		"path\\", "\\", "\\\\", "001", "${OTHER}", "\\$OTHER",
		"one\nFAKE=injected", "\"quoted\" 'single'", "\\n\\r", "line1\r\nline2",
	} {
		t.Run(value, func(t *testing.T) {
			env := map[string]string{"SOURCE": value, "OTHER": "unexpected"}
			got, err := parseDotenv("SOURCE=ignored\nCOPY=${SOURCE}\nQUOTED=\"$SOURCE\"\nNEXT=ok\n", env)
			require.NoError(t, err)
			require.Equal(t, value, got["SOURCE"])
			require.Equal(t, value, got["COPY"])
			require.Equal(t, value, got["QUOTED"])
			require.Equal(t, "ok", got["NEXT"])
			require.NotContains(t, got, "FAKE")
			require.Equal(t, value, env["SOURCE"])
		})
	}
}

func TestDotenvErrorsDoNotExposeValues(t *testing.T) {
	const secret = "do-not-log-this-secret"
	t.Setenv("HC_SECRET", secret)
	t.Setenv("HC_TRAILING", "path\\")
	clearConfigEnvironment(t, "HC_COPY")
	for _, content := range []string{
		"INVALID-KEY=" + secret,
		"MISSING " + secret,
		"GOOD=ok\nBAD=\"" + secret,
		"BAD=\"ok\" " + secret,
	} {
		_, err := NewEnvConfigFromString(content)
		require.ErrorIs(t, err, ErrInvalidValue)
		require.NotContains(t, err.Error(), secret)
		require.NotContains(t, err.Error(), "path\\")
		require.Contains(t, err.Error(), "dotenv line")
	}
	c, err := NewEnvConfigFromString("HC_COPY=${HC_TRAILING}\n")
	require.NoError(t, err)
	require.Equal(t, "path\\", c.ReadString("HC_COPY"))
}

func TestDotenvSyntaxAndExpansion(t *testing.T) {
	got, err := parseDotenv("# header\r\nexport HOST : localhost\r\n"+
		"EMPTY=\r\nURL=http://$HOST/${PORT} # comment\r\n"+
		"SINGLE='${HOST}'\nDOUBLE=\"line1\\nline2\\t\\\"quoted\\\"\" # comment\n"+
		"PATH=\"trailing\\\\\"\nAFTER=present\n"+
		"MULTI='first\nsecond'\nCHAIN=${MULTI}\n"+
		"LITERAL=\\$HOST\nESCAPED=\"\\$HOST\"\nHASH=value#hash\n"+
		"UNKNOWN=${MISSING}\n", map[string]string{"HOST": "production", "PORT": "8080"})
	require.NoError(t, err)
	require.Equal(t, map[string]string{
		"HOST": "production", "PORT": "8080", "EMPTY": "",
		"URL": "http://production/8080", "SINGLE": "${HOST}",
		"DOUBLE": "line1\nline2\t\"quoted\"", "PATH": "trailing\\", "AFTER": "present",
		"MULTI": "first\nsecond", "CHAIN": "first\nsecond",
		"LITERAL": "$HOST", "ESCAPED": "$HOST", "HASH": "value#hash", "UNKNOWN": "",
	}, got)
}
