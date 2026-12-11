package storage

import (
	"fmt"
	"strings"

	"github.com/go-hypercube/go-hypercube/internal/reflectutil"
)

// DiskKey identifies an application-defined destination independently of its driver.
// Its private label prevents raw string lookups. Equal labels represent equal keys.
type DiskKey struct {
	// label is immutable; Manager validates it at registration.
	label string
}

// NewDiskKey declares a disk label; NewManager validates registrations.
func NewDiskKey(label string) DiskKey { return DiskKey{label: label} }

// String returns the registration's diagnostic label.
func (k DiskKey) String() string { return k.label }

// Manager holds immutable typed registrations and never closes injected stores.
// The zero value is a usable empty manager. It is safe for concurrent use.
type Manager struct {
	// disks is a detached map that is never modified after construction.
	disks map[DiskKey]Store
}

// NewManager snapshots registrations, rejecting blank labels and nil stores.
func NewManager(disks map[DiskKey]Store) (*Manager, error) {
	m := &Manager{disks: make(map[DiskKey]Store, len(disks))}
	for key, store := range disks {
		if strings.TrimSpace(key.label) == "" || reflectutil.IsNil(store) {
			return nil, fmt.Errorf("%w: disk %q requires a label and store", ErrInvalidOptions, key)
		}
		m.disks[key] = store
	}
	return m, nil
}

// Disk selects exactly key; it never selects a default or falls back.
func (m *Manager) Disk(key DiskKey) (Store, error) {
	if m != nil {
		if store, ok := m.disks[key]; ok {
			return store, nil
		}
	}
	return nil, fmt.Errorf("%w: %q", ErrDiskNotFound, key)
}
