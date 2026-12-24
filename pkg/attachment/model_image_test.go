package attachment

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/png"
	"io"
	"os"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

func TestModelVariantPersistsSeparatelyAndCleansUp(t *testing.T) {
	var raw bytes.Buffer
	if err := png.Encode(&raw, image.NewGray(image.Rect(0, 0, 3000, 60))); err != nil {
		t.Fatal(err)
	}
	s := newTestStore(t)
	meta := PutMeta{Name: "photo.png", Mime: "image/png", Kind: "image", Width: 3000, Height: 60}
	d, err := s.PutRef(sessionOne, raw.Bytes(), meta)
	if err != nil {
		t.Fatal(err)
	}
	if d.ModelSHA256 == "" || d.Size != int64(raw.Len()) || d.Width != 3000 || d.Height != 60 {
		t.Fatalf("bad descriptor: %+v", d)
	}
	second, err := s.PutRef(sessionTwo, raw.Bytes(), meta)
	if err != nil {
		t.Fatal(err)
	}
	if second.ModelSHA256 != d.ModelSHA256 {
		t.Fatal("variant not deduplicated")
	}
	restarted, err := New(s.baseDir)
	if err != nil {
		t.Fatal(err)
	}
	if err = restarted.ReconcileExisting(map[string]bool{sessionOne: true, sessionTwo: true}); err != nil {
		t.Fatal(err)
	}
	reader, desc, err := restarted.Open(sessionOne, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	original, err := io.ReadAll(reader)
	_ = reader.Close()
	if err != nil || !bytes.Equal(original, raw.Bytes()) || desc.Size != int64(raw.Len()) || desc.Mime != meta.Mime {
		t.Fatal("original bytes or metadata changed")
	}
	msg := []core.Message{{Role: "user", Content: []core.Content{{Type: "image", AttachmentID: d.ID, MimeType: meta.Mime, AttachmentSize: d.Size}}}}
	out, err := restarted.MaterializeForProvider(sessionOne, msg, "anthropic")
	if err != nil {
		t.Fatal(err)
	}
	variant, err := base64.StdEncoding.DecodeString(out[0].Content[0].Data)
	if err != nil {
		t.Fatal(err)
	}
	if w, h := core.ImageDimensions(variant); w != 2000 || h != 40 {
		t.Fatalf("model dimensions %dx%d", w, h)
	}
	again, err := restarted.MaterializeForProvider(sessionOne, msg, "anthropic")
	if err != nil || again[0].Content[0].Data != out[0].Content[0].Data {
		t.Fatal("restart/replay not deterministic")
	}
	if msg[0].Content[0].Data != "" {
		t.Fatal("input mutated")
	}
	if err = restarted.RemoveRef(sessionOne, d.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(restarted.blobPath(d.ModelSHA256)); err != nil {
		t.Fatal("shared variant removed")
	}
	if err = restarted.ReleaseSession(sessionTwo); err != nil {
		t.Fatal(err)
	}
	for _, sha := range []string{d.SHA256, d.ModelSHA256} {
		if _, err = os.Stat(restarted.blobPath(sha)); !os.IsNotExist(err) {
			t.Fatalf("blob %s still exists: %v", sha, err)
		}
	}
}

func TestVariantAfterRollbackGCAndRollForward(t *testing.T) {
	s := newTestStore(t)
	var raw bytes.Buffer
	if err := png.Encode(&raw, image.NewGray(image.Rect(0, 0, 2400, 120))); err != nil {
		t.Fatal(err)
	}
	d, err := s.PutRef(sessionOne, raw.Bytes(), PutMeta{Mime: "image/png", Kind: "image"})
	if err != nil {
		t.Fatal(err)
	}
	input := []core.Message{{Role: "user", Content: []core.Content{{Type: "image", AttachmentID: d.ID}}}}
	check := func(store *Store, provider string, wantOriginal bool) {
		t.Helper()
		out, err := store.MaterializeForProvider(sessionOne, input, provider)
		if err != nil {
			t.Fatal(err)
		}
		b := out[0].Content[0]
		data, err := base64.StdEncoding.DecodeString(b.Data)
		if err != nil {
			t.Fatal(err)
		}
		if b.MimeType != "image/png" || bytes.Equal(data, raw.Bytes()) != wantOriginal {
			t.Fatalf("%s: wrong image, want original=%v", provider, wantOriginal)
		}
	}
	check(s, "anthropic", false)
	check(s, "openai", true)
	check(s, "", true)
	// The old collector knows only the original. It sweeps the other blob
	// after the grace period but doesn't rewrite the surviving session index.
	old, err := New(s.baseDir)
	if err != nil {
		t.Fatal(err)
	}
	old.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	if err = old.removeOrphanBlobs(catalog{d.SHA256: {Size: d.Size, RefCount: 1}}); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(s.blobPath(d.ModelSHA256)); !os.IsNotExist(err) {
		t.Fatal("old collector did not drop the variant")
	}
	next, err := New(s.baseDir)
	if err != nil {
		t.Fatal(err)
	}
	if err = next.ReconcileExisting(map[string]bool{sessionOne: true}); err != nil {
		t.Fatal(err)
	}
	check(next, "anthropic", true)
	if err = next.AddRef(sessionTwo, d); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(s.blobPath(d.SHA256)); err != nil {
		t.Fatal(err)
	}
	if _, err = next.MaterializeForProvider(sessionOne, input, "anthropic"); err == nil {
		t.Fatal("missing original and variant must fail")
	}
}
