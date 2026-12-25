package main

import (
	"os"
	"path/filepath"
	"strings"
	"time"
)

// staleStateTempAge is far longer than any save takes, so an older temporary
// file belongs to a save that was killed before its rename.
const staleStateTempAge = time.Hour

// removeStaleStateTemps deletes temporary files that interrupted saves left in
// dir. pattern is the store's own os.CreateTemp pattern, so other stores' files
// and anything not named by os.CreateTemp are kept. It is best effort: a
// failure here must not stop the save that follows.
func removeStaleStateTemps(dir, pattern string, now time.Time) {
	prefix, suffix, ok := strings.Cut(pattern, "*")
	if !ok || prefix == "" || suffix == "" {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		random, ok := strings.CutPrefix(entry.Name(), prefix)
		if !ok {
			continue
		}
		random, ok = strings.CutSuffix(random, suffix)
		if !ok || random == "" || strings.Trim(random, "0123456789") != "" {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || now.Sub(info.ModTime()) < staleStateTempAge {
			continue
		}
		_ = os.Remove(filepath.Join(dir, entry.Name()))
	}
}
