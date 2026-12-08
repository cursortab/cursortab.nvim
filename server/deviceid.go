package main

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"cursortab/logger"
)

// loadOrCreateDeviceID reads a persistent device ID from stateDir/device_id,
// or generates and stores a new UUID if the file doesn't exist. The file is
// linked into place complete, and only when absent: of servers starting
// together, all get the ID of the first.
func loadOrCreateDeviceID(stateDir string) string {
	if stateDir == "" {
		return newUUID4()
	}
	path := filepath.Join(stateDir, "device_id")
	if id := readDeviceID(path); id != "" {
		return id
	}

	id := newUUID4()
	tmp, err := os.CreateTemp(stateDir, "device_id-*")
	if err != nil {
		logger.Warn("failed to write device_id: %v", err)
		return id
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.WriteString(id)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Link(tmp.Name(), path)
	}
	if errors.Is(err, fs.ErrExist) {
		if stored := readDeviceID(path); stored != "" {
			return stored
		}
		// An empty file holds no ID: replace it.
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		logger.Warn("failed to write device_id: %v", err)
	}
	return id
}

// readDeviceID returns the device ID stored at path, "" when there is none.
func readDeviceID(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// newUUID4 generates an RFC 4122 version 4 UUID from 128 bits of
// cryptographically secure random data.
func newUUID4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	// Set version field (bits 4-7 of byte 6) to 0100 (version 4).
	b[6] = (b[6] & 0x0f) | 0x40
	// Set variant field (bits 6-7 of byte 8) to 10 (RFC 4122).
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
