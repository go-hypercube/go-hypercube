package plugin

import "io/fs"

// TranslationProvider optionally supplies plugin-owned JSON catalogs. Setup reads
// all providers before any Register hook, in lexical plugin-name order. Later
// providers override earlier defaults; application overrides always win. Providers
// must return their catalogs without acquiring resources or starting workers.
type TranslationProvider interface {
	// TranslationCatalogs returns embedded or otherwise startup-readable catalogs.
	// A nil filesystem contributes no messages.
	TranslationCatalogs() fs.FS
}
