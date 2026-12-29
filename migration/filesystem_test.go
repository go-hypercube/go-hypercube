package migration

import (
	"io/fs"
	"testing"
	"testing/fstest"

	"github.com/go-hypercube/go-hypercube/database"
	"github.com/stretchr/testify/require"
)

// TestExtractSubtree exercises generated migration directories, including unfinished scaffolds.
func TestExtractSubtree(t *testing.T) {
	files := fstest.MapFS{"migrations/README.md": {Data: []byte("Add SQL here")}}
	subtree, err := fs.Sub(files, "migrations")
	require.NoError(t, err)
	migrations, err := ExtractFromEmbedFs(subtree, database.SQLite)
	require.NoError(t, err)
	require.Empty(t, migrations)
	files["migrations/001_users.sql"] = &fstest.MapFile{Data: []byte("-- +migrate up\nCREATE TABLE users(id INT);\n-- +migrate down\nDROP TABLE users;")}
	migrations, err = ExtractFromEmbedFs(subtree, database.SQLite)
	require.NoError(t, err)
	require.Len(t, migrations, 1)
	files["migrations/002_unfinished.sql"] = &fstest.MapFile{Data: []byte("-- +migrate up\n-- TODO\n-- +migrate down\n-- TODO")}
	_, err = ExtractFromEmbedFs(subtree, database.SQLite)
	require.Error(t, err)
}
