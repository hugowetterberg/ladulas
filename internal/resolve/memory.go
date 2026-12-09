package resolve

import (
	"sort"
	"strings"
	"sync"
)

// MemoryStore is a [Store] held in memory: the Vault cache in ladulasd, which
// is dropped when the store seals, and a store for tests.
type MemoryStore struct {
	mu     sync.Mutex
	values map[string]string
}

// NewMemoryStore returns an empty store.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{values: make(map[string]string)}
}

// Get returns the value stored under name, or [ErrNotFound].
func (m *MemoryStore) Get(name string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	value, ok := m.values[name]
	if !ok {
		return "", ErrNotFound
	}

	return value, nil
}

// Put stores value under name.
func (m *MemoryStore) Put(name, value string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.values[name] = value

	return nil
}

// Clear forgets every value.
func (m *MemoryStore) Clear() {
	m.mu.Lock()
	defer m.mu.Unlock()

	clear(m.values)
}

// Names lists the stored names that start with prefix, sorted.
func (m *MemoryStore) Names(prefix string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()

	var names []string

	for name := range m.values {
		if strings.HasPrefix(name, prefix) {
			names = append(names, name)
		}
	}

	sort.Strings(names)

	return names
}
