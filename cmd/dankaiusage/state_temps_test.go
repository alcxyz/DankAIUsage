package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeAgedFile(t *testing.T, path string, age time.Duration) {
	t.Helper()
	if err := os.WriteFile(path, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	modified := time.Now().Add(-age)
	if err := os.Chtimes(path, modified, modified); err != nil {
		t.Fatal(err)
	}
}

func fileExists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Lstat(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return err == nil
}

func TestRemoveStaleStateTempsKeepsEverythingButItsOwnStaleFiles(t *testing.T) {
	dir := t.TempDir()
	stale := filepath.Join(dir, ".usage-history-123.tmp")
	writeAgedFile(t, stale, 2*time.Hour)

	kept := []string{
		".usage-history-456.tmp",       // a save still in progress
		".usage-history-notes.tmp",     // not named by os.CreateTemp
		".usage-history-.tmp",          // no random part
		".token-tracking-123.tmp",      // another store
		"usage-history.json",           // the state itself
		".usage-history-123.tmp.saved", // a user's copy
	}
	for _, name := range kept {
		age := 2 * time.Hour
		if name == ".usage-history-456.tmp" {
			age = 59 * time.Minute
		}
		writeAgedFile(t, filepath.Join(dir, name), age)
	}
	directory := filepath.Join(dir, ".usage-history-789.tmp")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(directory, old, old); err != nil {
		t.Fatal(err)
	}

	removeStaleStateTemps(dir, ".usage-history-*.tmp", time.Now())

	if fileExists(t, stale) {
		t.Error("stale temporary file was kept")
	}
	for _, name := range append(kept, filepath.Base(directory)) {
		if !fileExists(t, filepath.Join(dir, name)) {
			t.Errorf("%s was removed", name)
		}
	}
}

func TestEveryStateStoreRemovesItsStaleTempsOnSave(t *testing.T) {
	stores := []struct {
		name string
		temp string
		save func(path string) error
	}{
		{"token tracking", ".token-tracking-1.tmp", func(path string) error {
			return saveTokenTrackingState(path, defaultTokenTrackingState())
		}},
		{"usage history", ".usage-history-1.tmp", func(path string) error {
			return saveUsageHistoryState(path, usageHistoryState{})
		}},
		{"codex reset", ".codex-reset-1.tmp", func(path string) error {
			return saveCodexResetState(path, codexResetState{})
		}},
		{"diagnostics", ".diagnostics-1.tmp", func(path string) error {
			return atomicWriteDiagnosticFile(path, []byte("{}"))
		}},
		{"usage refresh", ".usage-refresh-1.tmp", func(path string) error {
			return atomicWriteUsageRefreshFile(path, []byte("{}"))
		}},
		{"claude prime", ".claude-prime-1.tmp", func(path string) error {
			return saveClaudePrimeState(path, claudePrimeState{})
		}},
		{"transcript cache", ".transcript-parse-cache-1.tmp", func(path string) error {
			return (&transcriptParseCache{path: path, changed: true}).save()
		}},
	}
	for _, store := range stores {
		t.Run(store.name, func(t *testing.T) {
			dir := t.TempDir()
			temp := filepath.Join(dir, store.temp)
			writeAgedFile(t, temp, 2*time.Hour)
			path := filepath.Join(dir, "state")
			if err := store.save(path); err != nil {
				t.Fatal(err)
			}
			if fileExists(t, temp) {
				t.Error("stale temporary file was kept")
			}
			if !fileExists(t, path) {
				t.Error("state was not saved")
			}
		})
	}
}
