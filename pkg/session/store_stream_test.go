package session

import (
	"bytes"
	"encoding/json"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

// maxWriteRecorder records the largest single Write it receives.
type maxWriteRecorder struct {
	buf      bytes.Buffer
	maxWrite int
}

func (w *maxWriteRecorder) Write(p []byte) (int, error) {
	if len(p) > w.maxWrite {
		w.maxWrite = len(p)
	}
	return w.buf.Write(p)
}

func streamingTestSession(n int, body string) *Session {
	sess := &Session{
		ID:          "0123456789abcdef01234567",
		Version:     SessionVersion,
		Created:     time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC),
		Updated:     time.Date(2026, 12, 3, 10, 0, 0, 123, time.UTC),
		Title:       "<b>títle</b> & \"quotes\"",
		TitleSource: "manual",
		Metadata:    map[string]any{"model": "anthropic/x", "cwd": "/tmp/a&b", "n": 3.5, "paths": []any{"/x", "<y>"}},
	}
	parent := ""
	for i := 0; i < n; i++ {
		msg := core.WrapMessage(core.NewUserMessage(body))
		msg.MsgID = ""
		e := Entry{
			ID:        strings.Repeat("e", 8) + string(rune('a'+i%26)) + strings.Repeat("0", 3) + itoa(i),
			ParentID:  parent,
			Timestamp: time.Date(2026, 12, 3, 9, 0, i, 0, time.UTC),
			Type:      EntryMessage,
			Message:   msg,
		}
		if i%7 == 3 {
			e.Message.Custom = map[string]any{"source": "event", "id": "n-" + itoa(i), "html": "<script>&</script>"}
		}
		sess.Entries = append(sess.Entries, e)
		parent = e.ID
	}
	sess.LeafID = parent
	sess.PromptContext = &PromptContext{Version: PromptContextVersion, CWD: "/w", Now: sess.Created, System: "sys <prompt> \u2028"}
	return sess
}

func itoa(i int) string {
	b, _ := json.Marshal(i)
	return string(b)
}

// Saving a session never holds the whole document in memory: it is written
// entry by entry, so no single write to the file carries more than the
// buffer or one entry. json.Encoder serializes the whole value into one
// buffer first, which for a 190 MB transcript peaked at over 400 MB of heap.
func TestEncodeSessionStreamsEntryByEntry(t *testing.T) {
	sess := streamingTestSession(500, strings.Repeat("x", 4096)) // ~2.2 MB document
	var w maxWriteRecorder
	if err := encodeSession(&w, sess); err != nil {
		t.Fatal(err)
	}
	if w.buf.Len() < 2<<20 {
		t.Fatalf("document is %d bytes, the test needs at least 2 MB", w.buf.Len())
	}
	if w.maxWrite > 512<<10 {
		t.Errorf("largest write is %d bytes of a %d-byte document: the session was buffered whole", w.maxWrite, w.buf.Len())
	}
}

// The streamed document is byte for byte the one json.Marshal produces, so
// every reader (the header-only list decoder, sameSavedHeader, a rollback to
// an older build) sees exactly what it saw before.
func TestEncodeSessionMatchesMarshal(t *testing.T) {
	v1 := &Session{ID: "0123456789abcdef01234567", Version: 1, Title: "v1", CompactionEpoch: 2,
		Messages: []core.AgentMessage{core.WrapMessage(core.NewUserMessage("a <b> & c")), core.WrapMessage(core.NewUserMessage("d"))}}
	cases := map[string]*Session{
		"v2 full":            streamingTestSession(40, "hello <world> & \"q\" \u2028 é"),
		"v2 no entries":      {ID: "0123456789abcdef01234567", Version: SessionVersion},
		"v2 one entry":       streamingTestSession(1, "x"),
		"v1 messages":        v1,
		"empty entries":      {ID: "0123456789abcdef01234567", Version: SessionVersion, Entries: []Entry{}, Messages: []core.AgentMessage{}},
		"nil metadata":       {ID: "0123456789abcdef01234567", Version: SessionVersion, Metadata: nil, PromptContext: &PromptContext{System: "s"}},
		"epoch only in tail": {ID: "0123456789abcdef01234567", Version: 1, CompactionEpoch: 7},
	}
	for name, sess := range cases {
		t.Run(name, func(t *testing.T) {
			want, err := json.Marshal(sess)
			if err != nil {
				t.Fatal(err)
			}
			var got bytes.Buffer
			if err := encodeSession(&got, sess); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got.Bytes(), want) {
				t.Errorf("streamed document differs from json.Marshal\n got: %.400s\nwant: %.400s", got.Bytes(), want)
			}
		})
	}
}

// encodeSession writes Session's fields by hand. A field added to Session
// must be added there too, in the same place, or saves would silently drop
// it: this test lists the JSON fields in their order and fails on any change.
func TestEncodeSessionKnowsEverySessionField(t *testing.T) {
	want := []string{"id", "version", "created", "updated", "title", "title_source", "metadata",
		"leaf_id", "entries", "messages", "compaction_epoch", "prompt_context"}
	var got []string
	typ := reflect.TypeOf(Session{})
	for i := 0; i < typ.NumField(); i++ {
		name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
		got = append(got, name)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Session's JSON fields changed:\n got %v\nwant %v\nupdate encodeSession (sessionHead/sessionTail) and this list", got, want)
	}
}

// A value that cannot be encoded fails the save before anything is
// published, as it did when the whole document was marshaled first.
func TestSaveWithUnencodableEntryKeepsPreviousFile(t *testing.T) {
	store := tempStore(t)
	sess := streamingTestSession(3, "ok")
	if err := store.Save(sess); err != nil {
		t.Fatal(err)
	}
	bad := *sess
	bad.Entries = append([]Entry(nil), sess.Entries...)
	bad.Entries[1].Message.Custom = map[string]any{"bad": func() {}}
	if err := store.Save(&bad); err == nil {
		t.Fatal("saving an unencodable entry succeeded")
	}
	loaded, err := store.Load(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Entries) != 3 || loaded.Entries[1].Message.Custom["bad"] != nil {
		t.Fatalf("previous file not intact: %d entries", len(loaded.Entries))
	}
	_ = io.Discard
}
