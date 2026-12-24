package anthropic

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
)

// imageTurns builds a chronological conversation carrying one image per user
// turn, so message order is age order: image 0 is the oldest.
func imageTurns(t *testing.T, images []string) []core.Message {
	t.Helper()
	msgs := make([]core.Message, 0, len(images)*2)
	for _, img := range images {
		msgs = append(msgs, core.Message{
			Role: "user",
			Content: []core.Content{
				core.TextContent("look"),
				core.ImageContent(img, "image/jpeg"),
			},
		})
		msgs = append(msgs, core.Message{
			Role:    "assistant",
			Content: []core.Content{core.TextContent("seen")},
		})
	}
	return msgs
}

func smallImages(t *testing.T, n int) []string {
	t.Helper()
	img := jpegB64(t, 100, 200)
	out := make([]string, n)
	for i := range out {
		out[i] = img
	}
	return out
}

// largeImages makes payloads comparable to the screenshots from the reported
// 413: roughly 1.3 MB decoded, or 1.7 MB once base64 encoded. The JPEG header
// stays valid so the normal dimension guard accepts it.
func largeImages(t *testing.T, n, decodedBytes int) []string {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(jpegB64(t, 100, 200))
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > decodedBytes {
		t.Fatalf("JPEG fixture is %d bytes, exceeds requested %d", len(raw), decodedBytes)
	}
	raw = append(raw, bytes.Repeat([]byte{0}, decodedBytes-len(raw))...)
	img := base64.StdEncoding.EncodeToString(raw)
	out := make([]string, n)
	for i := range out {
		out[i] = img
	}
	return out
}

// imageOutcomes flattens a converted request into the per-image outcome, in
// conversion order: "image" for a block that stayed an image, "text" otherwise.
func imageOutcomes(msgs []map[string]any) []string {
	var out []string
	for _, m := range msgs {
		if m["role"] != "user" {
			continue
		}
		content, _ := m["content"].([]any)
		out = append(out, outcomesInContent(content)...)
	}
	return out
}

func outcomesInContent(content []any) []string {
	var out []string
	for _, raw := range content {
		block, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		switch block["type"] {
		case "image":
			out = append(out, "image")
		case "text":
			if text, _ := block["text"].(string); strings.HasPrefix(text, "[image omitted") {
				out = append(out, "note:"+text)
			}
		case "tool_result":
			inner, _ := block["content"].([]any)
			out = append(out, outcomesInContent(inner)...)
		}
	}
	return out
}

func countImages(outcomes []string) (images, notes int) {
	for _, o := range outcomes {
		if o == "image" {
			images++
		} else {
			notes++
		}
	}
	return
}

// At the threshold the stricter cap never applies, so nothing is degraded.
func TestConvertMessages_TwentyImagesUntouched(t *testing.T) {
	result := convertMessages(imageTurns(t, smallImages(t, 20)), false)

	outcomes := imageOutcomes(result)
	images, notes := countImages(outcomes)
	if images != 20 || notes != 0 {
		t.Fatalf("got %d images and %d notes, want 20 and 0", images, notes)
	}
}

// Twenty screenshots can stay below the count limit while exceeding
// Anthropic's 32 MB request cap after base64 encoding. The oldest batch must
// step aside until their payload fits the conservative image budget.
func TestConvertMessages_TotalImageBudgetRetiresOldestBatch(t *testing.T) {
	const (
		screenshotBytes    = 1_300_000
		requestImageBudget = 28 * 1024 * 1024
	)
	result := convertMessages(imageTurns(t, largeImages(t, 20, screenshotBytes)), false)

	outcomes := imageOutcomes(result)
	images, notes := countImages(outcomes)
	if images != 4 || notes != 16 {
		t.Fatalf("got %d images and %d notes, want 4 and 16", images, notes)
	}
	for i := 0; i < 16; i++ {
		if outcomes[i] == "image" {
			t.Fatalf("image %d should be retired", i)
		}
	}
	if got := imageBase64Bytes(result); got > requestImageBudget {
		t.Fatalf("image payload is %d bytes, exceeds budget %d", got, requestImageBudget)
	}
	if got := serializedRequestBytes(t, imageTurns(t, largeImages(t, 20, screenshotBytes))); got > 32*1024*1024 {
		t.Fatalf("request body is %d bytes, exceeds Anthropic's 32 MiB limit", got)
	}
}

func TestConvertMessages_TotalImageBudgetLeavesSmallRequestUntouched(t *testing.T) {
	const (
		screenshotBytes    = 1_300_000
		requestImageBudget = 28 * 1024 * 1024
	)
	result := convertMessages(imageTurns(t, largeImages(t, 16, screenshotBytes)), false)

	images, notes := countImages(imageOutcomes(result))
	if images != 16 || notes != 0 {
		t.Fatalf("got %d images and %d notes, want 16 and 0", images, notes)
	}
	if got := imageBase64Bytes(result); got > requestImageBudget {
		t.Fatalf("image payload is %d bytes, exceeds budget %d", got, requestImageBudget)
	}
}

// Once a payload-triggered batch is retired, appending one more comparable
// screenshot must not move the cutoff and invalidate the cached prefix.
func TestConvertMessages_TotalImageBudgetRetirementIsBatched(t *testing.T) {
	const screenshotBytes = 1_300_000
	for _, n := range []int{20, 21} {
		outcomes := imageOutcomes(convertMessages(imageTurns(t, largeImages(t, n, screenshotBytes)), false))
		images, notes := countImages(outcomes)
		if images != n-16 || notes != 16 {
			t.Errorf("n=%d: got %d images and %d notes, want %d and %d", n, images, notes, n-16, 16)
		}
		for i := 0; i < 16; i++ {
			if outcomes[i] == "image" {
				t.Errorf("n=%d: image %d should stay retired", n, i)
			}
		}
	}
}

func imageBase64Bytes(msgs []map[string]any) int {
	total := 0
	for _, m := range msgs {
		content, _ := m["content"].([]any)
		total += contentImageBase64Bytes(content)
	}
	return total
}

func contentImageBase64Bytes(content []any) int {
	total := 0
	for _, raw := range content {
		block, _ := raw.(map[string]any)
		switch block["type"] {
		case "image":
			source, _ := block["source"].(map[string]any)
			data, _ := source["data"].(string)
			total += len(data)
		case "tool_result":
			inner, _ := block["content"].([]any)
			total += contentImageBase64Bytes(inner)
		}
	}
	return total
}

func serializedRequestBytes(t *testing.T, messages []core.Message) int {
	t.Helper()
	body, err := buildRequestBody(core.Request{
		Model:    core.Model{ID: "claude-sonnet-4-6"},
		Messages: messages,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	return len(body)
}

// One image over the threshold retires a whole batch of the oldest, regardless
// of how small those images are: the rule is count and age, not size.
func TestConvertMessages_FortyOneRetiresOldestBatch(t *testing.T) {
	result := convertMessages(imageTurns(t, smallImages(t, 41)), false)

	outcomes := imageOutcomes(result)
	if len(outcomes) != 41 {
		t.Fatalf("expected 41 image slots, got %d", len(outcomes))
	}
	for i, o := range outcomes {
		if i < 20 && o == "image" {
			t.Fatalf("image %d should be retired", i)
		}
		if i >= 20 && o != "image" {
			t.Fatalf("image %d should survive, got %q", i, o)
		}
	}
	if note := outcomes[0]; !strings.Contains(note, "100x200") || !strings.Contains(note, "Anthropic's image limits") {
		t.Fatalf("note should name the size and recovery action: %q", note)
	}
}

// The images that survive keep their full resolution even when they are far
// above the many-image cap: retiring the oldest brings the count back to 20,
// where the 2000 px cap does not apply.
func TestConvertMessages_OversizedNewestSurvive(t *testing.T) {
	images := smallImages(t, 25)
	tall := jpegB64(t, 1170, 2532)
	images = append(images, tall, tall)

	result := convertMessages(imageTurns(t, images), false)

	outcomes := imageOutcomes(result)
	if len(outcomes) != 27 {
		t.Fatalf("expected 27 image slots, got %d", len(outcomes))
	}
	images27, notes := countImages(outcomes)
	if images27 != 7 || notes != 20 {
		t.Fatalf("got %d images and %d notes, want 7 and 20", images27, notes)
	}
	for i := 0; i < 20; i++ {
		if outcomes[i] == "image" {
			t.Fatalf("image %d should be retired", i)
		}
	}
	if outcomes[25] != "image" || outcomes[26] != "image" {
		t.Fatalf("newest 1170x2532 images must survive: %v", outcomes[25:])
	}
}

// The retired set only moves when the count crosses a batch boundary, so the
// request bytes stay stable turn to turn and the prompt cache survives.
func TestConvertMessages_RetiredSetIsBatched(t *testing.T) {
	for _, tc := range []struct {
		n, wantRetired int
	}{
		{21, 0}, {40, 0}, {41, 20}, {42, 20}, {60, 20}, {61, 40},
	} {
		result := convertMessages(imageTurns(t, smallImages(t, tc.n)), false)
		outcomes := imageOutcomes(result)
		images, notes := countImages(outcomes)
		if notes != tc.wantRetired {
			t.Errorf("n=%d: retired %d, want %d", tc.n, notes, tc.wantRetired)
		}
		if images != tc.n-tc.wantRetired {
			t.Errorf("n=%d: kept %d, want %d", tc.n, images, tc.n-tc.wantRetired)
		}
		for i := 0; i < tc.wantRetired; i++ {
			if outcomes[i] == "image" {
				t.Errorf("n=%d: image %d should be retired", tc.n, i)
			}
		}
	}
}

// An image above the 8000 px cap is replaced by its own note and never reaches
// the wire, so it must not count toward the many-image threshold.
func TestConvertMessages_OversizedImageExcludedFromCount(t *testing.T) {
	images := smallImages(t, 40)
	huge := jpegB64(t, 100, core.MaxImageDimension+1)
	// Oldest is the huge one: if it counted, N would be 41 and a batch would
	// be retired.
	msgs := imageTurns(t, append([]string{huge}, images...))

	result := convertMessages(msgs, false)

	outcomes := imageOutcomes(result)
	if len(outcomes) != 41 {
		t.Fatalf("expected 41 image slots, got %d", len(outcomes))
	}
	if !strings.Contains(outcomes[0], "exceeds the 8000 px per-side limit") {
		t.Fatalf("oversized image should keep its own note: %q", outcomes[0])
	}
	kept, notes := countImages(outcomes)
	if kept != 40 || notes != 1 {
		t.Fatalf("got %d images and %d notes, want 40 and 1", kept, notes)
	}

	// One more small image tips the countable total to 41 and retires a batch,
	// and the oversized one still carries the oversize note.
	msgs = imageTurns(t, append([]string{huge}, smallImages(t, 41)...))
	outcomes = imageOutcomes(convertMessages(msgs, false))
	kept, notes = countImages(outcomes)
	if kept != 21 || notes != 21 {
		t.Fatalf("got %d images and %d notes, want 21 and 21", kept, notes)
	}
	if !strings.Contains(outcomes[0], "exceeds the 8000 px per-side limit") {
		t.Fatalf("oversized note lost: %q", outcomes[0])
	}
	if !strings.Contains(outcomes[1], "read the file again") {
		t.Fatalf("oldest small image should be retired: %q", outcomes[1])
	}
}

// Images arrive through the read tool far more often than through attachments,
// so tool_result content has to be counted and retired like any other.
func TestConvertMessages_ToolResultImagesCountAndRetire(t *testing.T) {
	img := jpegB64(t, 100, 400)
	var msgs []core.Message
	for i := 0; i < 41; i++ {
		msgs = append(msgs,
			core.Message{Role: "user", Content: []core.Content{core.TextContent("read it")}},
			core.Message{Role: "assistant", Content: []core.Content{
				core.ToolCallContent("t", "read", map[string]any{"path": "a.png"}),
			}},
			core.NewToolResultMessage("t", "read", []core.Content{
				core.ImageContent(img, "image/jpeg"),
			}, false),
		)
	}

	outcomes := imageOutcomes(convertMessages(msgs, false))
	images, notes := countImages(outcomes)
	if images != 21 || notes != 20 {
		t.Fatalf("got %d images and %d notes, want 21 and 20", images, notes)
	}
	for i := 0; i < 20; i++ {
		if outcomes[i] == "image" {
			t.Fatalf("tool_result image %d should be retired", i)
		}
	}
}

// Documents do not count toward the threshold on the direct API, so a
// conversation full of PDFs must not push images into retirement.
func TestConvertMessages_DocumentsDoNotCount(t *testing.T) {
	var msgs []core.Message
	img := jpegB64(t, 100, 200)
	for i := 0; i < 20; i++ {
		msgs = append(msgs, core.Message{Role: "user", Content: []core.Content{
			core.ImageContent(img, "image/jpeg"),
		}})
		msgs = append(msgs, core.Message{Role: "assistant", Content: []core.Content{
			core.TextContent("ok"),
		}})
	}
	for i := 0; i < 10; i++ {
		msgs = append(msgs, core.Message{Role: "user", Content: []core.Content{
			core.DocumentContent("ZGF0YQ==", "application/pdf", "report.pdf"),
		}})
		msgs = append(msgs, core.Message{Role: "assistant", Content: []core.Content{
			core.TextContent("ok"),
		}})
	}

	outcomes := imageOutcomes(convertMessages(msgs, false))
	images, notes := countImages(outcomes)
	if images != 20 || notes != 0 {
		t.Fatalf("got %d images and %d notes, want 20 and 0", images, notes)
	}
}

// An image whose header cannot be read still counts toward N and still
// consumes a retirement slot, and its note uses the dimension-less wording.
// A huge image hiding behind an unreadable header therefore cannot keep the
// wire request above the threshold.
func TestConvertMessages_UnreadableHeaderCountsAndRetires(t *testing.T) {
	garbage := base64.StdEncoding.EncodeToString([]byte("not an image at all"))
	images := append([]string{garbage}, smallImages(t, 21)...)
	msgs := convertMessages(imageTurns(t, images), false)

	outcomes := imageOutcomes(msgs)
	imgs, notes := countImages(outcomes)
	if imgs != 2 || notes != 20 {
		t.Fatalf("images = %d, notes = %d, want 2 kept and 20 retired", imgs, notes)
	}
	// The unreadable image is the oldest, so it must be among the retired,
	// with the dimension-less note.
	if !strings.HasPrefix(outcomes[0], "note:[image omitted: an older image was retired") {
		t.Fatalf("oldest outcome = %q, want dimension-less retirement note", outcomes[0])
	}
}

func TestMixedImageWireCrossings(t *testing.T) {
	small := jpegB64(t, 100, 200)
	tall := jpegB64(t, 10, 2001)
	unknown := base64.StdEncoding.EncodeToString([]byte("unknown dimensions"))
	for _, tc := range []struct {
		name, legacy             string
		at, retired40, retired41 int
	}{
		{"new", "", -1, 0, 20},
		{"oldest tall", tall, 0, 20, 20},
		{"last of retired batch unreadable", unknown, 19, 20, 20},
		{"first survivor tall", tall, 20, 20, 40},
		{"latest unreadable", unknown, 40, 0, 40},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := core.Request{Model: core.Model{ID: "claude-opus-5-6"}}
			var prev []byte
			var previousRetired int
			for i := 0; i < 42; i++ {
				data := small
				if i == tc.at {
					data = tc.legacy
				}
				image := core.ImageContent(data, "image/jpeg")
				if i%2 == 0 {
					r.Messages = append(r.Messages, core.Message{Role: "user", Content: []core.Content{image}})
				} else {
					r.Messages = append(r.Messages, core.Message{Role: "assistant", Content: []core.Content{core.ToolCallContent("t", "read", nil)}}, core.NewToolResultMessage("t", "read", []core.Content{image}, false))
				}
				if i >= 38 {
					var f requestFacts
					body, err := buildRequestBodyWith(r, false, false, func(ar *anthropicRequest) { f = ar.facts })
					if err != nil {
						t.Fatal(err)
					}
					want := tc.retired40
					if i >= 40 {
						want = tc.retired41
					}
					if f.retired != want || f.sent != i+1-want {
						t.Fatalf("n=%d %+v want %d retired", i+1, f, want)
					}
					if f.sent > 20 && tc.legacy != "" && bytes.Contains(body, []byte(tc.legacy)) {
						t.Fatal("unsafe legacy payload in >20 image request")
					}
					if prev != nil && previousRetired == f.retired {
						checkWirePrefix(t, prev, body)
					}
					if previousRetired != f.retired && prev != nil && bytes.Count(body, []byte("[image omitted:")) != f.retired {
						t.Fatal("no matching notes on wire")
					}
					previousRetired, prev = f.retired, body
				}
				r.Messages = append(r.Messages, effortReply(r.Model.ID, "medium"))
			}
		})
	}
}

func TestUnscaledOriginalKeepsTwentyImageSafetyLimit(t *testing.T) {
	// A collected model copy and a >25 MP image both reach the converter
	// as their original. They are legal on their own, never alongside 20 more.
	for _, width := range []int{2400, 5001} {
		raw, err := base64.StdEncoding.DecodeString(jpegB64(t, width, 20))
		if err != nil {
			t.Fatal(err)
		}
		if width == 5001 {
			i := bytes.Index(raw, []byte{0xff, 0xc0})
			if i < 0 {
				t.Fatal("missing JPEG frame")
			}
			raw[i+5], raw[i+6] = 0x13, 0x88
		}
		c := core.InlineImageContent(t.Context(), raw, "image/jpeg")
		if (width == 5001) != (c.ModelData == "") {
			t.Fatalf("unexpected variant for width %d", width)
		}
		msgs := imageTurns(t, smallImages(t, 20))
		msgs = append(msgs, core.Message{Role: "user", Content: []core.Content{core.ImageContent(c.Data, c.MimeType)}})
		body, err := buildRequestBody(core.Request{Model: core.Model{ID: "claude-opus-5-6"}, Messages: msgs}, false)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Count(body, []byte(`"type":"image"`)) != 1 || !bytes.Contains(body, []byte(c.Data)) {
			t.Fatalf("unsafe or missing original for width %d", width)
		}
	}
}
