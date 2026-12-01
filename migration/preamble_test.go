package migration

import (
	"testing"

	"github.com/go-hypercube/go-hypercube/database"
	"github.com/stretchr/testify/require"
)

func TestMigrationMarkersInsidePreambleComments(t *testing.T) {
	for _, dialect := range []database.Dialect{database.SQLite, database.MySQL, database.Postgres} {
		t.Run(string(dialect), func(t *testing.T) {
			content := "/* Example format:\n-- +migrate up\nSELECT 42;\n" +
				"-- +migrate down\n-- +migrate StatementBegin\n*/\n" +
				"-- +migrate up\nCREATE TABLE example (id INT);\n" +
				"-- +migrate down\nDROP TABLE example;\n"
			m, err := ParseRawMigration("example", content, dialect)
			require.NoError(t, err)
			require.Equal(t, []string{"CREATE TABLE example (id INT);"}, m.Up)
			require.Equal(t, []string{"DROP TABLE example;"}, m.Down)
			_, err = ParseRawMigration("unterminated", "/*\n-- +migrate up\nSELECT 1;\n-- +migrate down\nSELECT 2;\n", dialect)
			require.Error(t, err)
		})
	}
}
