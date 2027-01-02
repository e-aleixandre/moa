package unified

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

// decodeRequestedModelFromRunRequest extracts model_id, max_mode, parameters,
// and prompt_cache_key from a RunInferenceClientMessage{run_request}.
func decodeRunRequestForTest(t *testing.T, clientMsg []byte) (convID, cacheKey, modelID string, maxMode bool, params map[string]string) {
	t.Helper()
	params = map[string]string{}
	for len(clientMsg) > 0 {
		num, wt, n, err := ConsumeTag(clientMsg)
		if err != nil {
			t.Fatalf("clientMsg tag: %v", err)
		}
		clientMsg = clientMsg[n:]
		if num == 1 {
			rr, n, err := ConsumeBytes(clientMsg)
			if err != nil {
				t.Fatalf("run_request bytes: %v", err)
			}
			clientMsg = clientMsg[n:]
			for len(rr) > 0 {
				rnum, rwt, rn, err := ConsumeTag(rr)
				if err != nil {
					t.Fatalf("run_request tag: %v", err)
				}
				rr = rr[rn:]
				switch rnum {
				case 1:
					v, n, _ := ConsumeBytes(rr)
					convID = string(v)
					rr = rr[n:]
				case 3:
					rm, n, _ := ConsumeBytes(rr)
					rr = rr[n:]
					for len(rm) > 0 {
						mnum, mwt, mn, _ := ConsumeTag(rm)
						rm = rm[mn:]
						switch mnum {
						case 1:
							v, n, _ := ConsumeBytes(rm)
							modelID = string(v)
							rm = rm[n:]
						case 2:
							v, n, _ := ConsumeVarint(rm)
							maxMode = v != 0
							rm = rm[n:]
						case 3:
							p, n, _ := ConsumeBytes(rm)
							rm = rm[n:]
							var pid, pval string
							for len(p) > 0 {
								pnum, pwt, pn, _ := ConsumeTag(p)
								p = p[pn:]
								switch pnum {
								case 1:
									v, n, _ := ConsumeBytes(p)
									pid = string(v)
									p = p[n:]
								case 2:
									v, n, _ := ConsumeBytes(p)
									pval = string(v)
									p = p[n:]
								default:
									n, _ := SkipField(p, pwt)
									p = p[n:]
								}
							}
							params[pid] = pval
						default:
							n, _ := SkipField(rm, mwt)
							rm = rm[n:]
						}
					}
				case 28:
					v, n, _ := ConsumeBytes(rr)
					cacheKey = string(v)
					rr = rr[n:]
				default:
					n, _ := SkipField(rr, rwt)
					rr = rr[n:]
				}
			}
		} else {
			n, _ := SkipField(clientMsg, wt)
			clientMsg = clientMsg[n:]
		}
	}
	return convID, cacheKey, modelID, maxMode, params
}

func encodeServerRunReady(fp []byte) []byte {
	rr := AppendBytes(nil, 17, fp)
	return AppendMessageAlways(nil, 2, rr)
}

func encodeServerInvocationResp(invID string, streamResp []byte) []byte {
	var ir []byte
	ir = AppendString(ir, 1, invID)
	ir = AppendMessageAlways(ir, 2, streamResp)
	return AppendMessageAlways(nil, 3, ir)
}

func encodeServerInvocationEnd(invID string) []byte {
	ie := AppendString(nil, 1, invID)
	return AppendMessageAlways(nil, 4, ie)
}

func TestUnifiedHTTP2MultiTurnStreamingToolsAndThinkingReplay(t *testing.T) {
	var mu sync.Mutex
	turn := 0
	var capturedInvokeReqs [][]byte

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != runInferencePath {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.ProtoMajor != 2 {
			t.Errorf("expected HTTP/2, got %s", r.Proto)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer test-unified-jwt" {
			t.Errorf("Authorization = %q", got)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if got := r.Header.Get("DPoP"); got != "" {
			t.Errorf("unexpected DPoP header on inference call: %q", got)
		}
		if got := r.Header.Get("x-cursor-team-id"); got != "99" {
			t.Errorf("x-cursor-team-id = %q, want 99", got)
		}
		if got := r.Header.Get("x-cursor-checksum"); len(got) < 70 {
			t.Errorf("x-cursor-checksum too short: %q", got)
		}

		// Read client RunInferenceRunRequest frame.
		_, runReqPayload, err := ReadEnvelope(r.Body)
		if err != nil {
			t.Errorf("read run_request: %v", err)
			return
		}
		convID, cacheKey, modelID, maxMode, params := decodeRunRequestForTest(t, runReqPayload)
		if convID != "sess-grok5" || cacheKey != "sess-grok5" || modelID != "grok-5-beta" {
			t.Errorf("unexpected run_request conv=%q cache=%q model=%q", convID, cacheKey, modelID)
		}
		if maxMode || params["context"] != "256k" || params["reasoning_effort"] != "medium" {
			t.Errorf("unexpected medium params: maxMode=%v params=%v", maxMode, params)
		}

		w.Header().Set("Content-Type", "application/connect+proto")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)

		// Send run_ready.
		_ = WriteEnvelope(w, FlagNone, encodeServerRunReady([]byte("fp-1")))
		if flusher != nil {
			flusher.Flush()
		}

		// Read invoke_model frame.
		_, invPayload, err := ReadEnvelope(r.Body)
		if err != nil {
			t.Errorf("read invoke_model: %v", err)
			return
		}
		mu.Lock()
		turn++
		curTurn := turn
		capturedInvokeReqs = append(capturedInvokeReqs, append([]byte(nil), invPayload...))
		mu.Unlock()

		if curTurn == 1 {
			// Emit thinking part (gzipped to test FlagCompressed), tool call deltas, lineage tags, extended usage, invocation_end.
			var th []byte
			th = AppendString(th, 1, "Let me inspect the weather.")
			th = AppendString(th, 2, "sig-abc")
			th = AppendBool(th, 3, true)
			th = AppendString(th, 6, "redacted-xyz")
			thResp := AppendMessageAlways(nil, 9, th)
			var gzBuf bytes.Buffer
			gw := gzip.NewWriter(&gzBuf)
			_, _ = gw.Write(encodeServerInvocationResp("inv-1", thResp))
			_ = gw.Close()
			_ = WriteEnvelope(w, FlagCompressed, gzBuf.Bytes())

			var tc1 []byte
			tc1 = AppendString(tc1, 1, "call_1")
			tc1 = AppendString(tc1, 2, "get_weather")
			tc1 = AppendString(tc1, 3, `{"city":`)
			_ = WriteEnvelope(w, FlagNone, encodeServerInvocationResp("inv-1", AppendMessageAlways(nil, 2, tc1)))

			var tc2 []byte
			tc2 = AppendString(tc2, 1, "call_1")
			tc2 = AppendString(tc2, 2, "get_weather")
			tc2 = AppendString(tc2, 3, `"Madrid"}`)
			tc2 = AppendBool(tc2, 4, true)
			_ = WriteEnvelope(w, FlagNone, encodeServerInvocationResp("inv-1", AppendMessageAlways(nil, 2, tc2)))

			var lt []byte
			lt = AppendInt32(lt, 1, 1)
			lt = AppendString(lt, 2, "msg-lineage-1")
			lt = AppendString(lt, 3, "reason-lineage-1")
			lts := AppendMessageAlways(nil, 1, lt)
			_ = WriteEnvelope(w, FlagNone, encodeServerInvocationResp("inv-1", AppendMessageAlways(nil, 11, lts)))

			var eu []byte
			eu = AppendInt32(eu, 1, 1200)
			eu = AppendInt32(eu, 2, 300)
			eu = AppendInt32(eu, 3, 900)
			eu = AppendInt32(eu, 4, 100)
			_ = WriteEnvelope(w, FlagNone, encodeServerInvocationResp("inv-1", AppendMessageAlways(nil, 5, eu)))

			_ = WriteEnvelope(w, FlagNone, encodeServerInvocationEnd("inv-1"))
		} else {
			var txt []byte
			txt = AppendString(txt, 1, "It is 22C in Madrid.")
			txt = AppendBool(txt, 2, true)
			_ = WriteEnvelope(w, FlagNone, encodeServerInvocationResp("inv-2", AppendMessageAlways(nil, 1, txt)))
			_ = WriteEnvelope(w, FlagNone, encodeServerInvocationEnd("inv-2"))
		}
		if flusher != nil {
			flusher.Flush()
		}
		// Drain client finish_run.
		_, _ = io.Copy(io.Discard, r.Body)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()

	p := New("test-unified-jwt", 99, nil).WithHTTPClient(srv.Client()).WithBaseURL(srv.URL)
	model := core.Model{ID: "grok-5-beta", Provider: "xai", API: "xai-unified"}

	// Turn 1: prompt + custom tool.
	ch, err := p.Stream(context.Background(), core.Request{
		Model:  model,
		System: "You are concise.",
		Messages: []core.Message{
			{Role: "user", Content: []core.Content{core.TextContent("Weather in Madrid?")}},
		},
		Tools: []core.ToolSpec{{
			Name:        "get_weather",
			Description: "Fetch weather",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}`),
		}},
		Options: core.StreamOptions{PromptCacheKey: "sess-grok5", ThinkingLevel: "medium"},
	})
	if err != nil {
		t.Fatalf("turn 1 Stream: %v", err)
	}

	var turn1Msg *core.Message
	var thinkingDeltas, toolDeltas []string
	for ev := range ch {
		switch ev.Type {
		case core.ProviderEventThinkingDelta:
			thinkingDeltas = append(thinkingDeltas, ev.Delta)
		case core.ProviderEventToolCallDelta:
			toolDeltas = append(toolDeltas, ev.Delta)
		case core.ProviderEventDone:
			turn1Msg = ev.Message
		case core.ProviderEventError:
			t.Fatalf("turn 1 error: %v", ev.Error)
		}
	}
	if turn1Msg == nil {
		t.Fatal("turn 1 missing done message")
	}
	if turn1Msg.StopReason != "tool_use" {
		t.Fatalf("turn 1 StopReason = %q, want tool_use", turn1Msg.StopReason)
	}
	if strings.Join(thinkingDeltas, "") != "Let me inspect the weather." {
		t.Fatalf("unexpected thinking deltas: %v", thinkingDeltas)
	}
	if strings.Join(toolDeltas, "") != `{"city":"Madrid"}` {
		t.Fatalf("unexpected tool deltas: %v", toolDeltas)
	}
	if turn1Msg.Usage == nil || turn1Msg.Usage.Input != 1200 || turn1Msg.Usage.Output != 300 || turn1Msg.Usage.CacheRead != 900 || turn1Msg.Usage.CacheWrite != 100 {
		t.Fatalf("unexpected usage: %+v", turn1Msg.Usage)
	}

	// Verify thinking signature preserved sig, redacted_data, and lineage_tag.
	if len(turn1Msg.Content) != 2 || turn1Msg.Content[0].Type != "thinking" || turn1Msg.Content[1].Type != "tool_call" {
		t.Fatalf("unexpected turn 1 content: %+v", turn1Msg.Content)
	}
	meta := decodeThinkingMeta(turn1Msg.Content[0].ThinkingSignature)
	if meta.Signature != "sig-abc" || meta.RedactedData != "redacted-xyz" || meta.LineageTag != "reason-lineage-1" {
		t.Fatalf("thinking meta not preserved: %+v", meta)
	}
	if turn1Msg.Content[1].Arguments["city"] != "Madrid" {
		t.Fatalf("tool arguments = %+v", turn1Msg.Content[1].Arguments)
	}

	// Turn 2: replay turn1Msg + tool_result with is_error=false.
	ch2, err := p.Stream(context.Background(), core.Request{
		Model:  model,
		System: "You are concise.",
		Messages: []core.Message{
			{Role: "user", Content: []core.Content{core.TextContent("Weather in Madrid?")}},
			*turn1Msg,
			{Role: "tool_result", ToolCallID: "call_1", ToolName: "get_weather", Content: []core.Content{core.TextContent("22C sunny")}},
		},
		Options: core.StreamOptions{PromptCacheKey: "sess-grok5", ThinkingLevel: "medium"},
	})
	if err != nil {
		t.Fatalf("turn 2 Stream: %v", err)
	}
	var turn2Msg *core.Message
	for ev := range ch2 {
		switch ev.Type {
		case core.ProviderEventDone:
			turn2Msg = ev.Message
		case core.ProviderEventError:
			t.Fatalf("turn 2 error: %v", ev.Error)
		}
	}
	if turn2Msg == nil || turn2Msg.StopReason != "end_turn" || len(turn2Msg.Content) != 1 || turn2Msg.Content[0].Text != "It is 22C in Madrid." {
		t.Fatalf("unexpected turn 2 message: %+v", turn2Msg)
	}

	// Confirm the second invoke_model payload actually replayed the reasoning metadata and tool result.
	mu.Lock()
	turn2Bytes := capturedInvokeReqs[1]
	mu.Unlock()
	for _, needle := range []string{"sig-abc", "redacted-xyz", "reason-lineage-1", "22C sunny", "call_1"} {
		if !bytes.Contains(turn2Bytes, []byte(needle)) {
			t.Fatalf("turn 2 wire payload missing %q", needle)
		}
	}
}

func TestUnifiedXHighSelects576kMaxMode(t *testing.T) {
	var gotMaxMode bool
	var gotParams map[string]string

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, runReqPayload, err := ReadEnvelope(r.Body)
		if err != nil {
			t.Errorf("read run_request: %v", err)
			return
		}
		_, _, _, gotMaxMode, gotParams = decodeRunRequestForTest(t, runReqPayload)
		w.Header().Set("Content-Type", "application/connect+proto")
		w.WriteHeader(http.StatusOK)
		_ = WriteEnvelope(w, FlagNone, encodeServerRunReady(nil))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		_, _, _ = ReadEnvelope(r.Body)
		_ = WriteEnvelope(w, FlagNone, encodeServerInvocationEnd("inv"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		_, _ = io.Copy(io.Discard, r.Body)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()

	p := New("tok", 0, nil).WithHTTPClient(srv.Client()).WithBaseURL(srv.URL)
	ch, err := p.Stream(context.Background(), core.Request{
		Model:    core.Model{ID: "grok-5-beta", Provider: "xai"},
		Messages: []core.Message{{Role: "user", Content: []core.Content{core.TextContent("hi")}}},
		Options:  core.StreamOptions{ThinkingLevel: "xhigh"},
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	for range ch {
	}
	if !gotMaxMode || gotParams["context"] != "576k" || gotParams["reasoning_effort"] != "max" {
		t.Fatalf("xhigh mapping mismatch: maxMode=%v params=%v", gotMaxMode, gotParams)
	}
}

func TestUnifiedReactiveRefreshOn401(t *testing.T) {
	calls := 0
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("Authorization") == "Bearer stale-jwt" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Header.Get("Authorization") != "Bearer fresh-jwt" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _, _ = ReadEnvelope(r.Body)
		w.Header().Set("Content-Type", "application/connect+proto")
		w.WriteHeader(http.StatusOK)
		_ = WriteEnvelope(w, FlagNone, encodeServerRunReady(nil))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		_, _, _ = ReadEnvelope(r.Body)
		var txt []byte
		txt = AppendString(txt, 1, "refreshed ok")
		txt = AppendBool(txt, 2, true)
		_ = WriteEnvelope(w, FlagNone, encodeServerInvocationResp("inv", AppendMessageAlways(nil, 1, txt)))
		_ = WriteEnvelope(w, FlagNone, encodeServerInvocationEnd("inv"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		_, _ = io.Copy(io.Discard, r.Body)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()

	refreshCalls := 0
	p := New("stale-jwt", 0, func(_ context.Context, rejected string) (string, error) {
		refreshCalls++
		if rejected != "stale-jwt" {
			t.Errorf("rejected = %q, want stale-jwt", rejected)
		}
		return "fresh-jwt", nil
	}).WithHTTPClient(srv.Client()).WithBaseURL(srv.URL)

	ch, err := p.Stream(context.Background(), core.Request{
		Model:    core.Model{ID: "grok-5-beta", Provider: "xai"},
		Messages: []core.Message{{Role: "user", Content: []core.Content{core.TextContent("hi")}}},
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	var got string
	for ev := range ch {
		if ev.Type == core.ProviderEventDone && ev.Message != nil && len(ev.Message.Content) > 0 {
			got = ev.Message.Content[0].Text
		}
	}
	if calls != 2 || refreshCalls != 1 || got != "refreshed ok" {
		t.Fatalf("reactive refresh failed: calls=%d refresh=%d got=%q", calls, refreshCalls, got)
	}
}

func TestComputeChecksumDeterministic(t *testing.T) {
	ts := time.UnixMilli(1_767_382_000_000)
	cs := ComputeChecksum(ts, strings.Repeat("a", 64))
	if !strings.HasSuffix(cs, strings.Repeat("a", 64)) {
		t.Fatalf("checksum missing machineId suffix: %q", cs)
	}
	if len(cs) != 8+64 {
		t.Fatalf("checksum len = %d, want 72", len(cs))
	}
}
