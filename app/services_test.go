package app

import (
	"testing"

	"github.com/go-hypercube/go-hypercube/i18n"
	"github.com/go-hypercube/go-hypercube/plugin"
	"github.com/go-hypercube/go-hypercube/session"
	"github.com/go-hypercube/go-hypercube/storage"
	memorycache "github.com/go-hypercube/hypercube-cache-memory"
	"github.com/stretchr/testify/require"
)

// TestCoreServiceOverrides verifies constructor injection reaches the app and plugin scope.
func TestCoreServiceOverrides(t *testing.T) {
	provider, err := session.New(session.Options{Store: session.CacheStore{Cache: memorycache.New()}})
	require.NoError(t, err)
	translator, err := i18n.New(i18n.Options{})
	require.NoError(t, err)
	manager, err := storage.NewManager(nil)
	require.NoError(t, err)
	a, _ := newMockApp(t, "", func(o *Options) {
		o.Sessions = provider
		o.Translator = translator
		o.Storage = manager
	})
	scope := a.forPlugin(&fakePlugin{name: "core"})
	require.Same(t, provider, a.Sessions())
	require.Same(t, translator, a.Translator())
	require.Same(t, manager, a.Storage())
	require.Same(t, provider, scope.Sessions())
	require.Same(t, translator, scope.Translator())
	require.Same(t, manager, scope.Storage())
}

// TestCoreServicesIndependentOfContainer catches implicit bindings and runtime replacement.
func TestCoreServicesIndependentOfContainer(t *testing.T) {
	a, _ := newMockApp(t, "")
	provider, translator, manager := a.Sessions(), a.Translator(), a.Storage()
	require.NotNil(t, provider)
	require.NotNil(t, translator)
	require.NotNil(t, manager)
	_, err := manager.Disk(storage.NewDiskKey("missing"))
	require.ErrorIs(t, err, storage.ErrDiskNotFound)

	_, found := TryResolve[*session.Provider](a)
	require.False(t, found)
	_, found = TryResolve[*i18n.Translator](a)
	require.False(t, found)
	_, found = TryResolve[*storage.Manager](a)
	require.False(t, found)

	scope := a.forPlugin(&fakePlugin{name: "core"})
	Bind(a, new(session.Provider))
	Bind(a, new(i18n.Translator))
	Bind(a, new(storage.Manager))
	require.Same(t, provider, a.Sessions())
	require.Same(t, translator, a.Translator())
	require.Same(t, manager, a.Storage())
	require.Same(t, provider, scope.Sessions())
	require.Same(t, translator, scope.Translator())
	require.Same(t, manager, scope.Storage())

	plugin.Bind(*scope, "custom service", "example")
	require.Equal(t, "custom service", Resolve[string](a, "example"))
	require.Equal(t, "custom service", plugin.Resolve[string](*scope, "example"))
}
