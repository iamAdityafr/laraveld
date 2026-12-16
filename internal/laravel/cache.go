package laravel

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

type cacheEntry struct {
	modNano int64 // modtime unix-nanos
	size    int64
	val     any
}

// Cache maps an absolute file path to its last parse result, so Projects built
// per call skip re-parsing unchanged files. Keyed by absolute path, so roots
// never collide. Safe for concurrent use.
type Cache struct {
	mu      sync.RWMutex
	entries map[string]cacheEntry
}

// NewCache returns an empty Cache.
func NewCache() *Cache {
	return &Cache{mu: sync.RWMutex{}, entries: map[string]cacheEntry{}}
}

// loadCached returns parse(file) for the absolute path, reusing a cached result
// while the file's modtime and size are unchanged. The cached value MUST be
// treated as read-only by callers.
func loadCached[T any](cache *Cache, path string, parse func([]byte) (T, error)) (T, error) {
	var zero T

	info, err := os.Stat(path)
	if err != nil {
		return zero, fmt.Errorf("load %s: %w", filepath.Base(path), err)
	}

	modNano, size := info.ModTime().UnixNano(), info.Size()

	cache.mu.RLock()

	entry, cached := cache.entries[path]

	cache.mu.RUnlock()

	if cached && entry.modNano == modNano && entry.size == size {
		if val, isT := entry.val.(T); isT {
			return val, nil
		}
	}

	raw, err := os.ReadFile(path) //nolint:gosec // G304: reading the project's own files is the point
	if err != nil {
		return zero, fmt.Errorf("load %s: %w", filepath.Base(path), err)
	}

	val, err := parse(raw)
	if err != nil {
		return zero, err
	}

	cache.mu.Lock()
	cache.entries[path] = cacheEntry{modNano: modNano, size: size, val: val}
	cache.mu.Unlock()

	return val, nil
}
