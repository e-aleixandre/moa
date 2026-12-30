package session

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// racyWindow is how close to a sweep a file's mtime may be before the file is
// not cached. Saves replace the file by rename, so any save changes size or
// mtime, but two same-size saves inside one coarse filesystem clock tick would
// look identical; like git's "racily clean" entries, such files are re-read on
// the next sweep instead of trusted.
const racyWindow = 2 * time.Second

type cachedSummary struct {
	size    int64
	mtimeNS int64
	sum     Summary
}

// SummaryCache makes repeated ListAll sweeps incremental: a session file whose
// size and mtime are unchanged since it was last read reuses its Summary
// instead of being opened again. The zero value is ready to use and safe for
// concurrent use.
type SummaryCache struct {
	mu         sync.Mutex
	entries    map[string]cachedSummary
	unreadable []string
}

// UnreadableIDs returns IDs present on disk but missing a usable summary in
// the last sweep. Their attachments still belong to them.
func (c *SummaryCache) UnreadableIDs() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.unreadable...)
}

// ListAll returns exactly what the package-level ListAll returns for the
// current disk state.
func (c *SummaryCache) ListAll(baseDir string) ([]Summary, error) {
	if baseDir == "" {
		var err error
		baseDir, err = defaultBaseDir()
		if err != nil {
			return nil, err
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	c.unreadable = nil
	start := time.Now()
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	// Rebuilt each sweep so entries for vanished files (or unreadable
	// directories) are dropped.
	next := make(map[string]cachedSummary, len(c.entries))
	var all []Summary
	var errs []error
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		sums, err := c.listDir(filepath.Join(baseDir, e.Name()), start, next)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", e.Name(), err))
			continue
		}
		all = append(all, sums...)
	}
	c.entries = next

	sort.Slice(all, func(i, j int) bool {
		return all[i].Updated.After(all[j].Updated)
	})
	return all, errors.Join(errs...)
}

func (c *SummaryCache) listDir(dir string, start time.Time, next map[string]cachedSummary) ([]Summary, error) {
	files, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("session: list error: %w", err)
	}
	var sums []Summary
	for _, f := range files {
		if f.IsDir() || !strings.HasSuffix(f.Name(), ".json") {
			continue
		}
		id := strings.TrimSuffix(f.Name(), ".json")
		path := filepath.Join(dir, f.Name())
		info, err := f.Info()
		if err != nil {
			if ValidateID(id) == nil {
				c.unreadable = append(c.unreadable, id)
			}
			continue
		}
		size, mtime := info.Size(), info.ModTime().UnixNano()
		if hit, ok := c.entries[path]; ok && hit.size == size && hit.mtimeNS == mtime {
			next[path] = hit
			sums = append(sums, hit.sum)
			continue
		}
		sum, err := readSummary(path)
		if (err != nil || sum.ID != id) && ValidateID(id) == nil {
			c.unreadable = append(c.unreadable, id)
			// A misplaced transcript could belong to either ID.
			if ValidateID(sum.ID) == nil {
				c.unreadable = append(c.unreadable, sum.ID)
			}
			continue
		}
		if err != nil || sum.ID == "" {
			continue
		}
		if info.ModTime().Before(start.Add(-racyWindow)) {
			next[path] = cachedSummary{size: size, mtimeNS: mtime, sum: sum}
		}
		sums = append(sums, sum)
	}
	sort.Slice(sums, func(i, j int) bool {
		return sums[i].Updated.After(sums[j].Updated)
	})
	return sums, nil
}
