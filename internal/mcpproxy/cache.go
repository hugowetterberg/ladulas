package mcpproxy

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Cache is the per-server handshake cache the shim answers from when no executing machine
// is attached: the last initialize result and tools/list result, keyed by
// server name on the CPC.
type Cache interface {
	// Get returns the cached handshake for a server.
	Get(server string) (ServerHandshake, bool)
	// Put records a fresh handshake for a server.
	Put(server string, h ServerHandshake) error
}

// HandshakeFileMode is the mode [FileCache] creates its file with. The
// handshake cache holds nothing secret: it is the same initialize and
// tools/list output the server hands any client.
const HandshakeFileMode os.FileMode = 0o644

// FileCache is the handshake cache as a small JSON file keyed by server
// name, in the shape of the CPC's handshake.json. The path is injected so
// that a shim, the daemon and a test can each be pointed at their own.
//
// Every operation re-reads the file, because the shims of a CPC are separate
// processes and each of them owns only its own server's entry.
type FileCache struct {
	mu   sync.Mutex
	path string
}

// NewFileCache returns the cache stored at path. The file need not exist.
func NewFileCache(path string) *FileCache {
	return &FileCache{path: path}
}

// Path returns the file the cache is stored in.
func (c *FileCache) Path() string {
	return c.path
}

// Get returns the cached handshake for a server. A missing file, an
// unreadable one or an unparseable one is a cache miss rather than an
// error: the cache is an optimisation and the shim has a fallback.
func (c *FileCache) Get(server string) (ServerHandshake, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	content, err := c.read()
	if err != nil {
		return ServerHandshake{}, false
	}

	h, ok := content.Servers[server]

	return h, ok
}

// Put records a fresh handshake for a server, leaving the other servers'
// entries as they are.
func (c *FileCache) Put(server string, h ServerHandshake) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	content, err := c.read()
	if err != nil {
		return err
	}

	if content.Servers == nil {
		content.Servers = make(map[string]ServerHandshake)
	}

	if h.UpdatedAt.IsZero() {
		h.UpdatedAt = time.Now()
	}

	content.Servers[server] = h

	return c.write(content)
}

func (c *FileCache) read() (HandshakeFileContent, error) {
	var content HandshakeFileContent

	data, err := os.ReadFile(c.path)
	if err != nil {
		if os.IsNotExist(err) {
			return content, nil
		}

		return content, fmt.Errorf("read %s: %w", c.path, err)
	}

	if err := json.Unmarshal(data, &content); err != nil {
		return HandshakeFileContent{}, fmt.Errorf("decode %s: %w", c.path, err)
	}

	return content, nil
}

func (c *FileCache) write(content HandshakeFileContent) error {
	// Compact rather than indented, so that the cached initialize and
	// tools/list results come back out of the file exactly as the server
	// wrote them.
	data, err := json.Marshal(content)
	if err != nil {
		return fmt.Errorf("encode %s: %w", c.path, err)
	}

	data = append(data, '\n')

	dir := filepath.Dir(c.path)

	if mkErr := os.MkdirAll(dir, 0o700); mkErr != nil {
		return fmt.Errorf("create directory for %s: %w", c.path, mkErr)
	}

	// Written through a temporary file in the same directory so that a
	// shim that dies mid-write does not leave a truncated cache behind
	// for the next one to fail to parse.
	tmp, err := os.CreateTemp(dir, filepath.Base(c.path)+".*")
	if err != nil {
		return fmt.Errorf("create temporary file for %s: %w", c.path, err)
	}

	name := tmp.Name()

	defer func() {
		_ = tmp.Close()
		_ = os.Remove(name)
	}()

	if _, err := tmp.Write(data); err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}

	if err := tmp.Chmod(HandshakeFileMode); err != nil {
		return fmt.Errorf("set mode on %s: %w", name, err)
	}

	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close %s: %w", name, err)
	}

	if err := os.Rename(name, c.path); err != nil {
		return fmt.Errorf("replace %s: %w", c.path, err)
	}

	return nil
}

// MemoryCache is a handshake cache held in memory, for a shim that has
// nowhere to write and for tests. It is safe for concurrent use.
type MemoryCache struct {
	mu      sync.Mutex
	servers map[string]ServerHandshake
}

// NewMemoryCache returns an empty in-memory cache.
func NewMemoryCache() *MemoryCache {
	return &MemoryCache{servers: make(map[string]ServerHandshake)}
}

// Get returns the cached handshake for a server.
func (c *MemoryCache) Get(server string) (ServerHandshake, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	h, ok := c.servers[server]

	return h, ok
}

// Put records a fresh handshake for a server.
func (c *MemoryCache) Put(server string, h ServerHandshake) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.servers == nil {
		c.servers = make(map[string]ServerHandshake)
	}

	if h.UpdatedAt.IsZero() {
		h.UpdatedAt = time.Now()
	}

	c.servers[server] = h

	return nil
}

// toolSet maps a tools/list result to its tools by name, each rendered as
// canonical JSON, so that two results can be compared without depending on
// the order the server listed them in.
func toolSet(result json.RawMessage) (map[string]string, error) {
	if len(result) == 0 {
		return nil, nil
	}

	var list struct {
		Tools []json.RawMessage `json:"tools"`
	}

	if err := json.Unmarshal(result, &list); err != nil {
		return nil, fmt.Errorf("decode tools/list result: %w", err)
	}

	set := make(map[string]string, len(list.Tools))

	for _, raw := range list.Tools {
		var named struct {
			Name string `json:"name"`
		}

		if err := json.Unmarshal(raw, &named); err != nil {
			return nil, fmt.Errorf("decode tool: %w", err)
		}

		canonical, err := canonicalJSON(raw)
		if err != nil {
			return nil, err
		}

		set[named.Name] = canonical
	}

	return set, nil
}

// toolsDiffer reports whether two tools/list results describe a different
// set of tools. A result the shim never saw does not differ from anything:
// there is nothing for Claude to refresh.
func toolsDiffer(old, current json.RawMessage) (bool, error) {
	if len(old) == 0 {
		return false, nil
	}

	a, err := toolSet(old)
	if err != nil {
		return false, err
	}

	b, err := toolSet(current)
	if err != nil {
		return false, err
	}

	return !maps.Equal(a, b), nil
}

// canonicalJSON re-marshals a JSON value with sorted object keys, which is
// what encoding/json does for a map, so that two encodings of the same
// value compare equal.
func canonicalJSON(raw json.RawMessage) (string, error) {
	var v any

	if err := json.Unmarshal(raw, &v); err != nil {
		return "", fmt.Errorf("decode JSON value: %w", err)
	}

	data, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("encode JSON value: %w", err)
	}

	return string(data), nil
}
