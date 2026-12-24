package serve

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
)

func TestAttachmentModelVariantAndOriginalDownload(t *testing.T) {
	mgr := newTestManager(t, context.Background(), newMockProvider())
	const sid = "0123456789abcdef"
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, 3000, 60))); err != nil {
		t.Fatal(err)
	}
	original := b.Bytes()
	a := Attachment{Name: "screen.png", Mime: "image/png", Data: base64.StdEncoding.EncodeToString(original)}
	for _, stored := range []bool{false, true} {
		store := mgr.attachStore
		if !stored {
			store = nil
		}
		content, _, descriptors, err := buildAttachmentContent([]Attachment{a}, sid, nil, 0, store)
		if err != nil {
			t.Fatal(err)
		}
		var msgs []core.Message
		if stored {
			d := descriptors[0]
			server := httptest.NewServer(NewServer(mgr))
			resp := apiReq(t, server, http.MethodGet, "/api/sessions/"+sid+"/attachments/"+d.ID, "")
			data, err := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			server.Close()
			if err != nil || resp.StatusCode != 200 || !bytes.Equal(data, original) || resp.Header.Get("Content-Type") != "image/png" {
				t.Fatal("download changed")
			}
			msgs, err = store.MaterializeForProvider(sid, []core.Message{{Content: content}}, "anthropic")
			if err != nil {
				t.Fatal(err)
			}
		} else {
			if content[0].Data != a.Data {
				t.Fatal("inline original changed")
			}
			projected, _ := sanitizeHistoryMessage(core.WrapMessage(core.Message{Role: "user", Content: content}))
			wire, err := json.Marshal(projected)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(wire, []byte("model_data")) || bytes.Contains(wire, []byte("model_mime_type")) || projected.Content[0].Data != a.Data {
				t.Fatal("model variant exposed or original changed")
			}
			msgs = core.ModelImageMessages([]core.Message{{Content: content}})
		}
		model, err := base64.StdEncoding.DecodeString(msgs[0].Content[0].Data)
		if err != nil {
			t.Fatal(err)
		}
		if w, h := core.ImageDimensions(model); w != 2000 || h != 40 {
			t.Fatalf("model dimensions %dx%d", w, h)
		}
	}
}
