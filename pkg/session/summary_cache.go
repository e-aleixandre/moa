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
	mu      sync.Mutex
	entries map[string]cachedSummary
}

const maxSummaryWorkers = 8

type dirSweepResult struct {
	sums   []Summary
	cached []cachedPathSummary
	err    error
}

type cachedPathSummary struct {
	path  string
	entry cachedSummary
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

	start := time.Now()
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	var dirs []string
	for _, e := range entries {
		if e.IsDir() {
			dirs = append(dirs, e.Name())
		}
	}

	prev := c.entries
	results := make([]dirSweepResult, len(dirs))
	if len(dirs) <= 1 {
		for i, name := range dirs {
			sums, cached, err := listDirSnapshot(filepath.Join(baseDir, name), start, prev)
			if err != nil {
				err = fmt.Errorf("%s: %w", name, err)
			}
			results[i] = dirSweepResult{sums: sums, cached: cached, err: err}
		}
	} else {
		workers := min(len(dirs), maxSummaryWorkers)
		jobs := make(chan int, len(dirs))
		for i := range dirs {
			jobs <- i
		}
		close(jobs)
		var wg sync.WaitGroup
		wg.Add(workers)
		for w := 0; w < workers; w++ {
			go func() {
				defer wg.Done()
				for i := range jobs {
					name := dirs[i]
					sums, cached, err := listDirSnapshot(filepath.Join(baseDir, name), start, prev)
					if err != nil {
						err = fmt.Errorf("%s: %w", name, err)
					}
					results[i] = dirSweepResult{sums: sums, cached: cached, err: err}
				}
			}()
		}
		wg.Wait()
	}

	// Rebuilt each sweep so entries for vanished files (or unreadable
	// directories) are dropped.
	next := make(map[string]cachedSummary, len(prev))
	var all []Summary
	var errs []error
	for _, r := range results {
		if r.err != nil {
			errs = append(errs, r.err)
			continue
		}
		for _, kv := range r.cached {
			next[kv.path] = kv.entry
		}
		all = append(all, r.sums...)
	}
	c.entries = next

	sort.Slice(all, func(i, j int) bool {
		return all[i].Updated.After(all[j].Updated)
	})
	return all, errors.Join(errs...)
}

func listDirSnapshot(dir string, start time.Time, prev map[string]cachedSummary) ([]Summary, []cachedPathSummary, error) {
	files, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, fmt.Errorf("session: list error: %w", err)
	}
	var sums []Summary
	var cached []cachedPathSummary
	for _, f := range files {
		if f.IsDir() || !strings.HasSuffix(f.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, f.Name())
		info, err := f.Info()
		if err != nil {
			continue
		}
		size, mtime := info.Size(), info.ModTime().UnixNano()
		if hit, ok := prev[path]; ok && hit.size == size && hit.mtimeNS == mtime {
			cached = append(cached, cachedPathSummary{path: path, entry: hit})
			sums = append(sums, hit.sum)
			continue
		}
		sum, err := readSummary(path)
		if err != nil || sum.ID == "" {
			continue
		}
		if info.ModTime().Before(start.Add(-racyWindow)) {
			cached = append(cached, cachedPathSummary{path: path, entry: cachedSummary{size: size, mtimeNS: mtime, sum: sum}})
		}
		sums = append(sums, sum)
	}
	sort.Slice(sums, func(i, j int) bool {
		return sums[i].Updated.After(sums[j].Updated)
	})
	return sums, cached, nil
}
