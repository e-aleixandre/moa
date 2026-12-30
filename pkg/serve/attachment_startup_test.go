package serve

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/attachment"
	"github.com/e-aleixandre/moa/pkg/session"
)

func TestAttachmentStartup(t *testing.T) {
	for _, tc := range []string{"intact", "bad-header", "wrong-id", "unreadable-file", "unreadable-scope", "empty-root", "missing-root"} {
		t.Run(tc, func(t *testing.T) {
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			root := t.TempDir()
			base := filepath.Join(root, "sessions")
			dir := filepath.Join(root, "attachments", "v1")
			store, err := session.NewFileStore(base, root)
			must(err)
			parent, other := store.Create(), store.Create()
			must(store.Save(parent))
			must(store.Save(other))
			a, err := attachment.New(dir)
			must(err)
			put := func(id, text string) attachment.Descriptor {
				t.Helper()
				d, err := a.PutRef(id, []byte(text), attachment.PutMeta{Name: "file.txt", Mime: "text/plain", Kind: "document"})
				must(err)
				return d
			}
			priv := put(parent.ID, "private")
			shared := put(parent.ID, "shared")
			second := put(other.ID, "shared")
			stale := store.Create()
			orphan := put(stale.ID, "stale")
			view, err := a.EnsureView(parent.ID, priv.ID)
			must(err)
			path := filepath.Join(store.Dir(), parent.ID+".json")
			alias := store.Create()
			var misplaced attachment.Descriptor
			switch tc {
			case "wrong-id":
				misplaced = put(alias.ID, "misplaced")
				must(os.WriteFile(path, []byte(`{"id":"`+alias.ID+`"}`), 0600))
			case "bad-header":
				must(os.WriteFile(path, []byte(`{"id":`), 0600))
			case "unreadable-file", "unreadable-scope":
				if os.Geteuid() == 0 {
					t.Skip("requires an unprivileged user")
				}
				mode := os.FileMode(0600)
				if tc == "unreadable-scope" {
					mode = 0700
					path = store.Dir()
				}
				must(os.Chmod(path, 0))
				t.Cleanup(func() { must(os.Chmod(path, mode)) })
			case "empty-root", "missing-root":
				must(os.Rename(base, base+".offline"))
				if tc == "empty-root" {
					must(os.Mkdir(base, 0700))
				}
			}
			logs := captureLogs(t)
			mgr := startTestManager(t, t.Context(), ManagerConfig{WorkspaceRoot: root, SessionBaseDir: base})
			for _, ref := range []struct {
				id string
				d  attachment.Descriptor
			}{{parent.ID, priv}, {parent.ID, shared}, {other.ID, second}} {
				f, _, err := a.Open(ref.id, ref.d.ID)
				must(err)
				must(f.Close())
			}
			_, err = os.Stat(view)
			must(err)
			if tc == "empty-root" || tc == "missing-root" || tc == "unreadable-scope" {
				if !strings.Contains(logs.String(), "attachment startup reconcile") {
					t.Fatal("missing warning")
				}
				return
			}
			if _, ok := a.Lookup(stale.ID, orphan.ID); ok {
				t.Fatal("stale attachment survived reconciliation")
			}
			if tc == "wrong-id" {
				if _, ok := a.Lookup(alias.ID, misplaced.ID); !ok {
					t.Fatal("lost attachments of the ID in the header")
				}
			}
			if tc != "intact" {
				if got := mgr.List(); len(got) != 1 || got[0].ID != other.ID {
					t.Fatal("healthy session not listed")
				}
				if !strings.Contains(logs.String(), "session="+parent.ID) {
					t.Fatal("missing unreadable session ID")
				}
				return
			}
			must(mgr.Delete(parent.ID))
			if _, ok := a.Lookup(parent.ID, priv.ID); ok {
				t.Fatal("deleted session kept its index")
			}
			f, _, err := a.Open(other.ID, second.ID)
			must(err)
			must(f.Close())
		})
	}
}
