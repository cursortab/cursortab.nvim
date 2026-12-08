package main

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"cursortab/assert"
)

func TestServersStartingTogetherShareOneDeviceID(t *testing.T) {
	for range 50 {
		dir := t.TempDir()
		ids := make([]string, 8)
		var wg sync.WaitGroup
		for i := range ids {
			wg.Go(func() { ids[i] = loadOrCreateDeviceID(dir) })
		}
		wg.Wait()

		stored, err := os.ReadFile(filepath.Join(dir, "device_id"))
		assert.NoError(t, err, "read device_id")
		for _, id := range ids {
			assert.Equal(t, string(stored), id, "device id of a server")
		}
		entries, _ := os.ReadDir(dir)
		assert.Len(t, 1, entries, "files left in the state directory")
	}
}

func TestAnEmptyDeviceIDFileIsReplaced(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "device_id")
	assert.NoError(t, os.WriteFile(path, nil, 0o644), "write empty device_id")

	id := loadOrCreateDeviceID(dir)

	assert.Equal(t, id, loadOrCreateDeviceID(dir), "device id of the next server")
	stored, _ := os.ReadFile(path)
	assert.Equal(t, id, string(stored), "stored device id")
}
