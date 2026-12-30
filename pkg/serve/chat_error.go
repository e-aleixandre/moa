package serve

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/e-aleixandre/moa/pkg/session"
)

var chatErrorNames = []string{"Error", "TypeError", "RangeError", "ReferenceError", "SyntaxError", "URIError", "EvalError", "AggregateError"}
var chatErrorKind = regexp.MustCompile(`^[a-z_]{1,40}$`)

// Browsers and reloads share this bound, without keeping any session IDs.
func handleChatError() http.HandlerFunc {
	var mu sync.Mutex
	seen := make(map[string]bool)
	return func(w http.ResponseWriter, r *http.Request) {
		limitBody(w, r, 1024)
		var report struct {
			Build      string `json:"build_id"`
			Session    string `json:"session_id"`
			Name, Kind string
			Trace      [][]int
		}
		d := json.NewDecoder(r.Body)
		d.DisallowUnknownFields()
		media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || media != "application/json" || d.Decode(&report) != nil || d.Decode(&struct{}{}) != io.EOF ||
			!validBuildID(report.Build) || session.ValidateID(report.Session) != nil || strings.ToLower(report.Session) != report.Session ||
			!slices.Contains(chatErrorNames, report.Name) || !chatErrorKind.MatchString(report.Kind) || !validChatTrace(report.Trace) {
			http.Error(w, "invalid chat error report", http.StatusBadRequest)
			return
		}
		key := fmt.Sprintf("%s:%s:%s:%v", report.Build, report.Name, report.Kind, report.Trace)
		mu.Lock()
		first := len(seen) < 100 && !seen[key]
		if first {
			seen[key] = true
		}
		mu.Unlock()
		if first {
			slog.Warn("chat render error", "build_id", report.Build, "session_id", report.Session, "name", report.Name, "kind", report.Kind, "trace", report.Trace)
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func validChatTrace(trace [][]int) bool {
	if trace == nil || len(trace) > 5 {
		return false
	}
	for _, frame := range trace {
		if len(frame) != 2 || frame[0] < 1 || frame[0] > 9999999 || frame[1] < 1 || frame[1] > 9999999 {
			return false
		}
	}
	return true
}
