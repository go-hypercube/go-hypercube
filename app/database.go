package app

import "github.com/go-hypercube/go-hypercube/internal/dbstore"

// dbStore returns a store using the app's database connection and dialect.
func (app *App) dbStore() dbstore.Store {
	return dbstore.Store{DB: app.database, Dialect: app.dialect}
}
