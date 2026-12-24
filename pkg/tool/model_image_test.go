package tool

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"

	"github.com/e-aleixandre/moa/pkg/attachment"
	"github.com/e-aleixandre/moa/pkg/core"
)

func TestReadImageModelVariantStoreAndInline(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "screen.jpg")
	writeJPEG(t, path, 3000, 60)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	store, err := attachment.New(filepath.Join(dir, "store"))
	if err != nil {
		t.Fatal(err)
	}
	scope, err := attachment.NewScope(store, "test-session")
	if err != nil {
		t.Fatal(err)
	}
	for _, sc := range []*attachment.Scope{nil, scope} {
		ctx := attachment.WithScope(context.Background(), sc)
		r, err := readImage(ctx, path, "image/jpeg")
		if err != nil || r.IsError {
			t.Fatalf("read: %v %+v", err, r)
		}
		block := r.Content[0]
		var model []core.Message
		if sc == nil {
			if block.Data != base64.StdEncoding.EncodeToString(raw) {
				t.Fatal("inline original changed")
			}
			model = core.ModelImageMessages([]core.Message{{Content: []core.Content{block}}})
		} else {
			f, d, err := store.Open("test-session", block.AttachmentID)
			if err != nil {
				t.Fatal(err)
			}
			_ = f.Close()
			if d.ModelSHA256 == "" {
				t.Fatal("no model blob")
			}
			model, err = store.MaterializeForProvider("test-session", []core.Message{{Content: []core.Content{block}}}, "anthropic")
			if err != nil {
				t.Fatal(err)
			}
		}
		b, err := base64.StdEncoding.DecodeString(model[0].Content[0].Data)
		if err != nil {
			t.Fatal(err)
		}
		if w, h := core.ImageDimensions(b); w != 2000 || h != 40 {
			t.Fatalf("model %dx%d", w, h)
		}
	}
}
