package session

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

// A randomized model-based crash test of the tail journal. A real FileStore
// is driven through full saves, journal appends (entries and leaf-only
// records), clears, torn and damaged tails; a reference model tracks the
// acknowledged durable state (entries and leaf). After every operation the
// on-disk states a crash could leave are rebuilt in fresh directories and both
// loaders must return exactly the durable state.

type fileSnap struct {
	data  []byte
	mtime time.Time
}

type dirSnap map[string]fileSnap

func readSnap(t *testing.T, dir string) dirSnap {
	t.Helper()
	des, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	s := dirSnap{}
	for _, de := range des {
		if !de.Type().IsRegular() {
			continue
		}
		p := filepath.Join(dir, de.Name())
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		s[de.Name()] = fileSnap{data: data, mtime: info.ModTime()}
	}
	return s
}

func (s dirSnap) clone() dirSnap {
	c := make(dirSnap, len(s))
	for k, v := range s {
		c[k] = v
	}
	return c
}

func writeSnap(t *testing.T, dir string, s dirSnap) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, f := range s {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, f.data, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, f.mtime, f.mtime); err != nil {
			t.Fatal(err)
		}
	}
}

func canonState(t *testing.T, entries []Entry, leaf string) string {
	t.Helper()
	if entries == nil {
		entries = []Entry{}
	}
	b, err := json.Marshal(struct {
		E []Entry `json:"e"`
		L string  `json:"l"`
	}{entries, leaf})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type walStats struct {
	ops, saves, appends, leafOnly, clears, staleKept, torn, garbage, fallbacks int
	crashStates, loads, recoveries, collisions                                 int
}

type walModel struct {
	t        *testing.T
	rng      *rand.Rand
	seed     int
	full     bool // every torn offset, not a sample
	store    *FileStore
	dir      string
	crashDir string
	crashN   int
	sess     *Session
	tree     *Tree

	want     string // durable state (canonical)
	walCount int
	walLeaf  string

	journalExists  bool
	journalLive    bool
	journalIDs     map[string]bool
	journalCorrupt bool
	asides         int

	st *walStats
}

func (m *walModel) jname() string { return m.sess.ID + ".wal.jsonl" }
func (m *walModel) fname() string { return m.sess.ID + ".json" }

func (m *walModel) fail(format string, args ...any) {
	m.t.Helper()
	m.t.Fatalf("seed %d op %d: %s", m.seed, m.st.ops, fmt.Sprintf(format, args...))
}

var walAlphabet = []string{"a", "b", "z", " ", "\n", "\"", "\\", "ñ", "€", "😀", "}", "{", "\t", "\x00"}

func (m *walModel) text() string {
	n := 1 + m.rng.Intn(300)
	if m.rng.Intn(20) == 0 {
		n = 4000 + m.rng.Intn(8000) // records that span pages
	}
	var b strings.Builder
	for b.Len() < n {
		b.WriteString(walAlphabet[m.rng.Intn(len(walAlphabet))])
	}
	return b.String()
}

func (m *walModel) mutate() {
	entries := m.tree.Entries()
	if len(entries) > 0 && m.rng.Intn(4) == 0 {
		e := entries[m.rng.Intn(len(entries))]
		if e.Message.Role == "user" && m.rng.Intn(2) == 0 {
			_, _ = m.tree.BranchBefore(e.ID)
		} else {
			_ = m.tree.Branch(e.ID)
		}
		return
	}
	role := "user"
	if m.rng.Intn(2) == 0 {
		role = "assistant"
	}
	m.tree.Append(Entry{Type: EntryMessage, Message: core.WrapMessage(core.Message{Role: role, Content: []core.Content{core.TextContent(m.text())}})})
}

// rewindOnly drops what was not yet durable and moves the leaf of the
// durable tree to one of its entries (or the root), so the next append is a
// leaf-only record.
func (m *walModel) rewindOnly() {
	var s struct {
		E []Entry `json:"e"`
		L string  `json:"l"`
	}
	if err := json.Unmarshal([]byte(m.want), &s); err != nil {
		m.t.Fatal(err)
	}
	if len(s.E) == 0 {
		return
	}
	tr, err := NewTreeFromEntries(s.E, s.L)
	if err != nil {
		m.fail("%v", err)
	}
	e := s.E[m.rng.Intn(len(s.E))]
	if e.Message.Role == "user" && m.rng.Intn(2) == 0 {
		_, _ = tr.BranchBefore(e.ID)
	} else {
		_ = tr.Branch(e.ID)
	}
	m.tree = tr
}

// checkCrash rebuilds s in a fresh directory and loads it with both loaders.
// recover also saves what was loaded, as the first full save after a restart
// does, and loads again.
func (m *walModel) checkCrash(label string, s dirSnap, want string, recover bool) {
	m.t.Helper()
	dir := filepath.Join(m.crashDir, strconv.Itoa(m.crashN))
	m.crashN++
	writeSnap(m.t, dir, s)
	defer func() { _ = os.RemoveAll(dir) }()
	st, err := NewFileStore(dir, "")
	if err != nil {
		m.t.Fatal(err)
	}
	m.st.crashStates++
	var loaded *Session
	for _, l := range []struct {
		name string
		load func(string) (*Session, error)
	}{{"LoadReadOnly", st.LoadReadOnly}, {"Load", st.Load}} {
		got, err := l.load(m.sess.ID)
		if err != nil {
			m.fail("%s: %s: %v", label, l.name, err)
		}
		m.st.loads++
		if g := canonState(m.t, got.Entries, got.LeafID); g != want {
			m.fail("%s: %s returned %d entries leaf %q, want the durable state\n got: %.400s\nwant: %.400s", label, l.name, len(got.Entries), got.LeafID, g, want)
		}
		loaded = got
	}
	if !recover {
		return
	}
	m.st.recoveries++
	if err := st.Save(loaded); err != nil {
		m.fail("%s: recovery save: %v", label, err)
	}
	if st.HasJournal(m.sess.ID) {
		m.fail("%s: the journal outlived the recovery save", label)
	}
	got, err := st.Load(m.sess.ID)
	if err != nil {
		m.fail("%s: load after recovery: %v", label, err)
	}
	if g := canonState(m.t, got.Entries, got.LeafID); g != want {
		m.fail("%s: recovery save changed the conversation", label)
	}
	// The chain continues on the recovered store.
	tr, err := NewTreeFromEntries(got.Entries, got.LeafID)
	if err != nil {
		m.fail("%s: %v", label, err)
	}
	tr.Append(Entry{Type: EntryMessage, Message: core.WrapMessage(core.NewUserMessage("after recovery"))})
	entries, leaf := tr.Snapshot()
	if err := st.AppendJournal(m.sess.ID, len(got.Entries), got.LeafID, entries[len(got.Entries):], leaf); err != nil {
		m.fail("%s: append after recovery: %v", label, err)
	}
	got, err = st.LoadReadOnly(m.sess.ID)
	if err != nil {
		m.fail("%s: %v", label, err)
	}
	if canonState(m.t, got.Entries, got.LeafID) != canonState(m.t, entries, leaf) {
		m.fail("%s: an append after recovery was not merged", label)
	}
}

func (m *walModel) checkDisk() {
	m.t.Helper()
	if got := m.store.HasJournal(m.sess.ID); got != m.journalExists {
		m.fail("journal on disk = %v, model says %v", got, m.journalExists)
	}
	aside, _ := filepath.Glob(filepath.Join(m.dir, m.jname()+".unapplied-*"))
	if len(aside) != m.asides {
		m.fail("%d journals set aside, model says %d", len(aside), m.asides)
	}
	tmps, _ := filepath.Glob(filepath.Join(m.dir, ".*.tmp"))
	if len(tmps) != 0 {
		m.fail("temporary files left: %v", tmps)
	}
}

func (m *walModel) save(crashAfterRename bool) {
	m.t.Helper()
	pre := readSnap(m.t, m.dir)
	preWant := m.want
	entries, leaf := m.tree.Snapshot()
	m.sess.Entries, m.sess.LeafID = entries, leaf
	asideBefore, _ := filepath.Glob(filepath.Join(m.dir, m.jname()+".unapplied-*"))
	if err := m.store.Save(m.sess); err != nil {
		m.fail("save: %v", err)
	}
	m.st.saves++
	want := canonState(m.t, entries, leaf)
	ids := make(map[string]bool, len(entries))
	for _, e := range entries {
		ids[e.ID] = true
	}
	expectAside := false
	if m.journalExists {
		expectAside = m.journalCorrupt
		for id := range m.journalIDs {
			if !ids[id] {
				expectAside = true
			}
		}
	}
	if expectAside {
		m.asides++
	}
	post := readSnap(m.t, m.dir)
	newAside := map[string]bool{}
	asideAfter, _ := filepath.Glob(filepath.Join(m.dir, m.jname()+".unapplied-*"))
	for _, a := range asideAfter {
		newAside[filepath.Base(a)] = true
	}
	for _, a := range asideBefore {
		delete(newAside, filepath.Base(a))
	}
	if pre[m.fname()].mtime.Equal(post[m.fname()].mtime) && len(pre[m.fname()].data) == len(post[m.fname()].data) {
		m.st.collisions++
	}

	// (d) Crash before the rename: the previous file, its journal, and the
	// synced temporary file that never got its name.
	d := pre.clone()
	d[".session-crash.tmp"] = post[m.fname()]
	m.checkCrash("before rename", d, preWant, m.rng.Intn(4) == 0)

	// (c) Crash between the rename and the retire: the new file and the
	// journal as it was.
	if pj, ok := pre[m.jname()]; ok {
		c := post.clone()
		for a := range newAside {
			delete(c, a)
		}
		c[m.jname()] = pj
		m.checkCrash("between rename and retire", c, want, true)
		if crashAfterRename {
			// Leave that state on the real store and carry on from it.
			m.st.staleKept++
			p := filepath.Join(m.dir, m.jname())
			if err := os.WriteFile(p, pj.data, 0o600); err != nil {
				m.t.Fatal(err)
			}
			for a := range newAside {
				if err := os.Remove(filepath.Join(m.dir, a)); err != nil {
					m.t.Fatal(err)
				}
			}
			if expectAside {
				m.asides--
			}
			m.journalLive = false
			m.want, m.walCount, m.walLeaf = want, len(entries), leaf
			return
		}
	}
	m.journalExists, m.journalLive, m.journalIDs, m.journalCorrupt = false, false, nil, false
	m.want, m.walCount, m.walLeaf = want, len(entries), leaf
}

func (m *walModel) appendJournal() {
	m.t.Helper()
	entries, leaf := m.tree.Snapshot()
	tail := entries[m.walCount:]
	if len(tail) == 0 && leaf == m.walLeaf {
		return // nothing new: the persister writes nothing
	}
	pre := readSnap(m.t, m.dir)
	preWant := m.want
	asideBefore, _ := filepath.Glob(filepath.Join(m.dir, m.jname()+".unapplied-*"))
	err := m.store.AppendJournal(m.sess.ID, m.walCount, m.walLeaf, tail, leaf)
	if m.journalCorrupt {
		if err == nil {
			m.fail("append over a damaged journal succeeded")
		}
		if after := readSnap(m.t, m.dir); !bytes.Equal(after[m.jname()].data, pre[m.jname()].data) {
			m.fail("a refused append changed the journal")
		}
		// The persister saves the whole session instead.
		m.st.fallbacks++
		m.save(false)
		return
	}
	if err != nil {
		m.fail("append: %v", err)
	}
	m.st.appends++
	if len(tail) == 0 {
		m.st.leafOnly++
	}
	inPlace := m.journalLive
	if !inPlace {
		m.journalIDs = map[string]bool{}
		// A stale journal with records is kept aside whole, not overwritten.
		asideAfter, _ := filepath.Glob(filepath.Join(m.dir, m.jname()+".unapplied-*"))
		if n := len(asideAfter) - len(asideBefore); n > 0 {
			if n != 1 || !m.journalExists {
				m.fail("append set %d journals aside (one existed: %v)", n, m.journalExists)
			}
			old := map[string]bool{}
			for _, a := range asideBefore {
				old[a] = true
			}
			for _, a := range asideAfter {
				if data, _ := os.ReadFile(a); !old[a] && !bytes.Equal(data, pre[m.jname()].data) {
					m.fail("the journal kept aside differs from the stale one")
				}
			}
			m.asides += n
		}
	}
	for _, e := range tail {
		m.journalIDs[e.ID] = true
	}
	m.journalExists, m.journalLive = true, true
	want := canonState(m.t, entries, leaf)
	m.want, m.walCount, m.walLeaf = want, len(entries), leaf
	post := readSnap(m.t, m.dir)

	// Crash before anything of the append reached the disk.
	m.checkCrash("before append", pre, preWant, false)
	if !inPlace {
		// A replaced journal is published by rename: the old one, plus the
		// temporary file that never got its name.
		s := pre.clone()
		s[".wal-crash.tmp"] = post[m.jname()]
		m.checkCrash("before journal rename", s, preWant, false)
		return
	}
	pj := pre[m.jname()].data
	trimmed := pj[:bytes.LastIndexByte(pj, '\n')+1]
	postJ := post[m.jname()].data
	if !bytes.HasPrefix(postJ, trimmed) {
		m.fail("the append rewrote earlier records")
	}
	if len(postJ) == 0 || postJ[len(postJ)-1] != '\n' {
		m.fail("the journal does not end in a complete record after an append")
	}
	line := postJ[len(trimmed):]
	if bytes.Count(line, []byte{'\n'}) != 1 {
		m.fail("the append left %q after the last complete record", line[:min(len(line), 80)])
	}
	torn := func(label string, j []byte, recover bool) {
		s := post.clone()
		f := s[m.jname()]
		f.data = j
		s[m.jname()] = f
		m.checkCrash(label, s, preWant, recover)
	}
	join := func(parts ...[]byte) []byte { return bytes.Join(parts, nil) }
	var offsets []int
	if m.full {
		for k := 0; k < len(line); k++ {
			offsets = append(offsets, k)
		}
	} else {
		offsets = []int{0, len(line) - 1}
		for i := 0; i < 6; i++ {
			offsets = append(offsets, m.rng.Intn(len(line)))
		}
	}
	rec := m.rng.Intn(len(offsets))
	for i, k := range offsets {
		m.st.torn++
		torn(fmt.Sprintf("torn at %d/%d", k, len(line)), join(trimmed, line[:k]), i == rec)
		// A torn write after the untrimmed garbage of an earlier one.
		if len(pj) != len(trimmed) && i == 0 {
			torn("torn after an untrimmed tail", join(pj, line[:k]), false)
		}
	}
	zeros := make([]byte, len(line))
	m.st.garbage += 4
	torn("zeros, no newline", join(trimmed, zeros), false)
	k := m.rng.Intn(len(line) - 1) // line[:len(line)-1] is the whole record
	g := join(trimmed, line[:k], zeros[:len(line)-1-k], []byte("\n"))
	torn(fmt.Sprintf("prefix %d then zeros and a newline", k), g, true)
	torn("zeros and a newline", join(trimmed, zeros[:len(line)-1], []byte("\n")), false)
	torn("unterminated object and a newline", join(trimmed, line[:len(line)-2], []byte("\n")), false)
}

// injectTorn leaves an unfinished write at the end of the real journal.
func (m *walModel) injectTorn() {
	if !m.journalExists {
		return
	}
	var junk []byte
	switch m.rng.Intn(3) {
	case 0:
		rec := fmt.Sprintf(`{"v":1,"file_size":%d,"file_mtime":1,"base_count":%d,"base_leaf":%q,"leaf":"x","entries":[{"id":"`, m.rng.Intn(1e6), m.walCount, m.walLeaf)
		junk = []byte(rec[:1+m.rng.Intn(len(rec)-1)])
	case 1:
		junk = make([]byte, 1+m.rng.Intn(5000))
	default:
		junk = make([]byte, 1+m.rng.Intn(200))
		for i := range junk {
			junk[i] = byte(m.rng.Intn(256))
			if junk[i] == '\n' {
				junk[i] = ' '
			}
		}
	}
	m.appendRaw(junk)
	m.st.torn++
}

// injectGarbage appends a complete line that is not a record.
func (m *walModel) injectGarbage() {
	if !m.journalExists {
		return
	}
	lines := []string{"{not json}\n", strings.Repeat("\x00", 40) + "\n", `{"v":2,"entries":[]}` + "\n", "\n"}
	m.appendRaw([]byte(lines[m.rng.Intn(len(lines))]))
	m.journalCorrupt = true
	m.st.garbage++
}

func (m *walModel) appendRaw(b []byte) {
	f, err := os.OpenFile(filepath.Join(m.dir, m.jname()), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		m.t.Fatal(err)
	}
	if _, err := f.Write(b); err != nil {
		m.t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		m.t.Fatal(err)
	}
}

func envInt(name string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(name)); err == nil && v >= 0 {
		return v
	}
	return def
}

func (a *walStats) add(b *walStats) {
	a.saves += b.saves
	a.appends += b.appends
	a.leafOnly += b.leafOnly
	a.clears += b.clears
	a.staleKept += b.staleKept
	a.torn += b.torn
	a.garbage += b.garbage
	a.fallbacks += b.fallbacks
	a.crashStates += b.crashStates
	a.loads += b.loads
	a.recoveries += b.recoveries
	a.collisions += b.collisions
}

func TestJournalCrashModel(t *testing.T) {
	// The model restores each crash state by copying files back, which gives
	// them new inodes; a real crash keeps them. Stamp by size and mtime here.
	defer func(f func(os.FileInfo) uint64) { inodeOf = f }(inodeOf)
	inodeOf = func(os.FileInfo) uint64 { return 0 }
	seeds := envInt("MOA_WAL_SEEDS", 20)
	ops := envInt("MOA_WAL_OPS", 40)
	fullSeeds := envInt("MOA_WAL_FULL_SEEDS", 2)
	first := envInt("MOA_WAL_SEED0", 1)
	if testing.Short() {
		seeds = 20
	}
	if !testing.Verbose() {
		defer slog.SetDefault(slog.Default())
		slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	}
	var mu sync.Mutex
	total := &walStats{}
	start := time.Now()
	// Each seed is fsync-bound, not CPU-bound: run them side by side.
	t.Run("seeds", func(t *testing.T) {
		for seed := first; seed < first+seeds; seed++ {
			full := seed-first < fullSeeds
			t.Run(strconv.Itoa(seed), func(t *testing.T) {
				t.Parallel()
				st := runJournalModel(t, seed, ops, full)
				mu.Lock()
				total.add(st)
				mu.Unlock()
			})
		}
	})
	st := total
	t.Logf("%d seeds x %d ops in %s: %d saves (%d stale journals kept, %d clears, %d fallbacks), %d appends (%d leaf-only), %d torn and %d garbage tails; %d crash states, %d loads, %d recoveries; same-stamp publishes %d",
		seeds, ops, time.Since(start).Round(time.Second), st.saves, st.staleKept, st.clears, st.fallbacks, st.appends, st.leafOnly, st.torn, st.garbage, st.crashStates, st.loads, st.recoveries, st.collisions)
}

func runJournalModel(t *testing.T, seed, ops int, full bool) *walStats {
	root := t.TempDir()
	st := &walStats{}
	dir := filepath.Join(root, "s")
	store, err := NewFileStore(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	m := &walModel{
		t: t, rng: rand.New(rand.NewSource(int64(seed))), seed: seed, full: full,
		store: store, dir: dir, crashDir: filepath.Join(root, "c"),
		tree: NewTree(), st: st,
	}
	m.sess = store.Create()
	if err := store.Save(m.sess); err != nil {
		t.Fatal(err)
	}
	m.want = canonState(t, nil, "")
	for op := 0; op < ops; op++ {
		st.ops = op
		for n := m.rng.Intn(4); n > 0; n-- {
			m.mutate()
		}
		switch r := m.rng.Intn(100); {
		case r < 10:
			m.rewindOnly()
			m.appendJournal()
		case r < 45:
			m.appendJournal()
		case r < 65:
			m.save(false)
		case r < 73:
			m.save(true)
		case r < 80:
			m.tree = NewTree()
			m.st.clears++
			m.save(m.rng.Intn(3) == 0)
		case r < 92:
			m.injectTorn()
		default:
			m.injectGarbage()
		}
		m.checkDisk()
		m.checkCrash("after the operation", readSnap(t, dir), m.want, m.rng.Intn(3) == 0)
	}
	if err := store.Delete(m.sess.ID); err != nil {
		t.Fatal(err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, m.sess.ID+"*")); len(left) != 0 {
		t.Fatalf("seed %d: delete left %v", seed, left)
	}
	return st
}

// --- Stamp collisions -------------------------------------------------------

// pinClock fixes Updated, so two saves of the same conversation have the
// same size.
func pinClock(t *testing.T) {
	t.Helper()
	old := nowFunc
	fixed := time.Date(2026, 12, 3, 10, 0, 0, 123456789, time.UTC)
	nowFunc = func() time.Time { return fixed }
	t.Cleanup(func() { nowFunc = old })
}

// collide saves sess, gives the new file the size-equal old file's mtime and
// puts the old journal back: a crash between rename and retire with both
// files stamped alike.
func collide(t *testing.T, store *FileStore, sess *Session, oldInfo os.FileInfo, wal []byte) {
	t.Helper()
	path := filepath.Join(store.Dir(), sess.ID+".json")
	if err := store.Save(sess); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != oldInfo.Size() {
		t.Fatalf("fixture: sizes %d and %d differ", info.Size(), oldInfo.Size())
	}
	if err := os.Chtimes(path, oldInfo.ModTime(), oldInfo.ModTime()); err != nil {
		t.Fatal(err)
	}
	aside, _ := filepath.Glob(filepath.Join(store.Dir(), sess.ID+".wal.jsonl.unapplied-*"))
	for _, a := range aside {
		_ = os.Remove(a)
	}
	if err := os.WriteFile(filepath.Join(store.Dir(), sess.ID+".wal.jsonl"), wal, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestJournalStampCollision(t *testing.T) {
	// Each case publishes a file with the size and mtime of the one the
	// journal was written over (a crash between the rename and the retire,
	// within one mtime tick) and loads. Only the base check stands between
	// the stale record and the new file.
	t.Run("unmerged same-size rewrite, record kept aside", func(t *testing.T) {
		pinClock(t)
		store, sess, tree := journalFixture(t)
		path := filepath.Join(store.Dir(), sess.ID+".json")
		info, _ := os.Stat(path)
		appendMsg(tree, "user", "second")
		journalTail(t, store, sess.ID, tree, 2, sess.LeafID)
		wal, _ := os.ReadFile(filepath.Join(store.Dir(), sess.ID+".wal.jsonl"))
		collide(t, store, sess, info, wal)
		// The record was written over the previous file, not this one (another
		// inode): it is not applied, and the next publish keeps it aside.
		got, err := store.Load(sess.ID)
		if err != nil {
			t.Fatal(err)
		}
		if texts(got) != "first|reply" {
			t.Fatalf("a record written over another file was applied: %q", texts(got))
		}
		if err := store.Save(got); err != nil {
			t.Fatal(err)
		}
		aside, _ := filepath.Glob(filepath.Join(store.Dir(), sess.ID+".wal.jsonl.unapplied-*"))
		if len(aside) != 1 {
			t.Fatalf("the unapplied record was not kept aside: %v", aside)
		}
	})
	t.Run("merged file, stale record refused by base", func(t *testing.T) {
		store, sess, tree := journalFixture(t)
		path := filepath.Join(store.Dir(), sess.ID+".json")
		appendMsg(tree, "user", "second")
		journalTail(t, store, sess.ID, tree, 2, sess.LeafID)
		wal, _ := os.ReadFile(filepath.Join(store.Dir(), sess.ID+".wal.jsonl"))
		sess.Entries, sess.LeafID = tree.Snapshot()
		if err := store.Save(sess); err != nil {
			t.Fatal(err)
		}
		// Forge the old record's stamp to the new file's: what a same-size,
		// same-tick publish would produce.
		info, _ := os.Stat(path)
		var r journalRecord
		if err := json.Unmarshal(bytes.TrimSpace(wal), &r); err != nil {
			t.Fatal(err)
		}
		r.FileSize, r.FileMtime = info.Size(), info.ModTime().UnixNano()
		line, _ := json.Marshal(r)
		if err := os.WriteFile(filepath.Join(store.Dir(), sess.ID+".wal.jsonl"), append(line, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := store.Load(sess.ID)
		if err != nil {
			t.Fatal(err)
		}
		if texts(got) != "first|reply|second" || len(got.Entries) != 3 {
			t.Fatalf("stale record applied twice: %q", texts(got))
		}
	})
	t.Run("cleared session", func(t *testing.T) {
		pinClock(t)
		store, err := NewFileStore(t.TempDir(), "")
		if err != nil {
			t.Fatal(err)
		}
		sess := store.Create()
		if err := store.Save(sess); err != nil {
			t.Fatal(err)
		}
		info, _ := os.Stat(filepath.Join(store.Dir(), sess.ID+".json"))
		tree := NewTree()
		appendMsg(tree, "user", "cleared later")
		entries, leaf := tree.Snapshot()
		if err := store.AppendJournal(sess.ID, 0, "", entries, leaf); err != nil {
			t.Fatal(err)
		}
		wal, _ := os.ReadFile(filepath.Join(store.Dir(), sess.ID+".wal.jsonl"))
		collide(t, store, sess, info, wal) // the Clear's save
		got, err := store.Load(sess.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Entries) != 0 {
			t.Fatalf("a cleared session came back after a crash before the retire: %q", texts(got))
		}
	})
	t.Run("rewind undone", func(t *testing.T) {
		pinClock(t)
		store, sess, tree := journalFixture(t)
		info, _ := os.Stat(filepath.Join(store.Dir(), sess.ID+".json"))
		first := tree.Entries()[0].ID
		if err := tree.Branch(first); err != nil {
			t.Fatal(err)
		}
		journalTail(t, store, sess.ID, tree, 2, sess.LeafID) // leaf-only record
		wal, _ := os.ReadFile(filepath.Join(store.Dir(), sess.ID+".wal.jsonl"))
		if err := tree.Branch(sess.LeafID); err != nil { // and back
			t.Fatal(err)
		}
		sess.Entries, sess.LeafID = tree.Snapshot()
		collide(t, store, sess, info, wal)
		got, err := store.Load(sess.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.LeafID != sess.LeafID {
			t.Fatalf("leaf %s after the crash, want the published %s", got.LeafID, sess.LeafID)
		}
	})
}

// How often two publishes on this filesystem share an mtime and a size.
// Opt-in: MOA_WAL_MEASURE=1.
func TestJournalMeasurePublishStamps(t *testing.T) {
	if os.Getenv("MOA_WAL_MEASURE") == "" {
		t.Skip("set MOA_WAL_MEASURE=1")
	}
	n := envInt("MOA_WAL_MEASURE_N", 500)
	store, sess, tree := journalFixture(t)
	path := filepath.Join(store.Dir(), sess.ID+".json")
	stamp := func() fileStamp {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return stampOf(info)
	}
	sameMtime, sameStamp := 0, 0
	minGap := int64(1 << 62)
	prev := stamp()
	start := time.Now()
	for i := 0; i < n; i++ {
		if err := store.Save(sess); err != nil {
			t.Fatal(err)
		}
		cur := stamp()
		if cur.mtime == prev.mtime {
			sameMtime++
			if cur.size == prev.size {
				sameStamp++
			}
		}
		if g := cur.mtime - prev.mtime; g < minGap {
			minGap = g
		}
		prev = cur
	}
	el := time.Since(start)
	t.Logf("back-to-back Save x%d: %s each; same mtime %d, same size+mtime %d, smallest mtime gap %s",
		n, el/time.Duration(n), sameMtime, sameStamp, time.Duration(minGap))

	// Save -> AppendJournal -> Save, the sequence a crash before the retire
	// leaves stamped alike.
	sameMtime, sameStamp, minGap = 0, 0, 1<<62
	start = time.Now()
	for i := 0; i < n/2; i++ {
		if err := store.Save(sess); err != nil {
			t.Fatal(err)
		}
		a := stamp()
		_, leaf := tree.Snapshot()
		if err := store.AppendJournal(sess.ID, len(sess.Entries), sess.LeafID, nil, leaf); err != nil {
			t.Fatal(err)
		}
		if err := store.Save(sess); err != nil {
			t.Fatal(err)
		}
		b := stamp()
		if a.mtime == b.mtime {
			sameMtime++
			if a.size == b.size {
				sameStamp++
			}
		}
		if g := b.mtime - a.mtime; g < minGap {
			minGap = g
		}
	}
	t.Logf("Save, AppendJournal, Save x%d: %s each; same mtime %d, same size+mtime %d, smallest mtime gap %s",
		n/2, time.Since(start)/time.Duration(n/2), sameMtime, sameStamp, time.Duration(minGap))
	// The kernel's coarse clock: distinct values of back-to-back writes
	// to a scratch file without syncs.
	scratch := filepath.Join(store.Dir(), "scratch")
	distinct, last, gaps := 0, int64(0), int64(1<<62)
	for i := 0; i < 2000; i++ {
		if err := os.WriteFile(scratch, []byte{byte(i)}, 0o600); err != nil {
			t.Fatal(err)
		}
		info, _ := os.Stat(scratch)
		m := info.ModTime().UnixNano()
		if m != last {
			if last != 0 && m-last < gaps {
				gaps = m - last
			}
			distinct++
			last = m
		}
	}
	t.Logf("unsynced writes x2000: %d distinct mtimes, smallest step %s", distinct, time.Duration(gaps))
}
