package serve

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/e-aleixandre/moa/pkg/askuser"
	"github.com/e-aleixandre/moa/pkg/attachment"
	"github.com/e-aleixandre/moa/pkg/tool"
)

// Limits of a case's files. They are read whole, so they also bound memory.
const (
	maxCaseImageBytes = 8 << 20
	maxCasePageBytes  = 2 << 20
	maxCaseTotalBytes = 32 << 20
)

// copyCaseMaterial takes the copies a case shows: each file the questions
// name is read once, now, and stored as an attachment of the session, so what
// the user sees is what the agent had when it asked, whatever happens to the
// file later. The questions get the copies' URLs. The copies go with the
// session when it is deleted.
//
// A file is one the session could read: the same workspace, symlink and deny
// rules as the read tool. discard drops the copies, for a post that did not
// happen.
func (m *Manager) copyCaseMaterial(sess *ManagedSession, questions []askuser.Question) (discard func(), err error) {
	var stored []string
	discard = func() {
		for _, id := range stored {
			if err := m.attachStore.RemoveRef(sess.ID, id); err != nil {
				slog.Warn("questions: dropping an unused copy failed", "session", sess.ID, "attachment", id, "error", err)
			}
		}
	}
	total := 0
	keep := func(path, name string, limit int, mimeOf func(path string, data []byte) (string, error)) (string, error) {
		if m.attachStore == nil {
			return "", fmt.Errorf("files cannot be attached to a question here")
		}
		data, err := readSessionFile(sess, path, limit)
		if err != nil {
			return "", err
		}
		if total += len(data); total > maxCaseTotalBytes {
			return "", fmt.Errorf("the case's files exceed %d MB together", maxCaseTotalBytes>>20)
		}
		mime, err := mimeOf(path, data)
		if err != nil {
			return "", err
		}
		if name == "" {
			name = filepath.Base(path)
		}
		d, err := sess.attachmentScope.Put(data, attachment.PutMeta{Name: name, Mime: mime, Kind: "question"})
		if err != nil {
			return "", fmt.Errorf("copying %s: %w", path, err)
		}
		stored = append(stored, d.ID)
		return fmt.Sprintf("/api/sessions/%s/attachments/%s", sess.ID, d.ID), nil
	}
	for _, q := range questions {
		if q.Case == nil {
			continue
		}
		for i := range q.Case.Material {
			mat := &q.Case.Material[i]
			if mat.Kind == askuser.MaterialPage {
				if mat.URL, err = keep(mat.Path, "", maxCasePageBytes, casePageMIME); err != nil {
					discard()
					return nil, err
				}
			}
			for j := range mat.Images {
				img := &mat.Images[j]
				if img.URL, err = keep(img.Path, "", maxCaseImageBytes, caseImageMIME); err != nil {
					discard()
					return nil, err
				}
				if img.Name == "" {
					img.Name = filepath.Base(img.Path)
				}
			}
		}
	}
	return discard, nil
}

// readSessionFile reads a file as the session's read tool could, up to limit.
// The path is resolved, checked and opened as send_file does: what is checked
// is what is read.
func readSessionFile(sess *ManagedSession, path string, limit int) ([]byte, error) {
	cfg := tool.ToolConfig{WorkspaceRoot: sess.CWD, PathPolicy: sess.pathPolicy}
	resolved, err := tool.SafePath(cfg, path)
	if err != nil {
		return nil, err
	}
	canonical, err := canonicalArtifactPath(cfg, resolved)
	if err != nil {
		return nil, fmt.Errorf("cannot read %s: %w", path, err)
	}
	if gate := sess.runtime.Context().GetGate(); gate != nil {
		for _, p := range []string{path, resolved, canonical} {
			if gate.CheckDeny("read", map[string]any{"path": p}) != nil {
				return nil, fmt.Errorf("cannot read %s: denied by policy", path)
			}
		}
	}
	file, info, err := openArtifactPath(canonical)
	if err != nil {
		return nil, fmt.Errorf("cannot read %s: %w", path, err)
	}
	defer func() { _ = file.Close() }()
	if info.Size() > int64(limit) {
		return nil, fmt.Errorf("%s is too large (%s), max %d MB", path, humanSize(info.Size()), limit>>20)
	}
	data, err := io.ReadAll(io.LimitReader(file, int64(limit)+1))
	if err != nil {
		return nil, fmt.Errorf("cannot read %s: %w", path, err)
	}
	if len(data) > limit {
		return nil, fmt.Errorf("%s is too large, max %d MB", path, limit>>20)
	}
	return data, nil
}

// caseImageMIME trusts the bytes, never the name.
func caseImageMIME(path string, data []byte) (string, error) {
	mime := http.DetectContentType(data)
	if !inlineAttachmentMIMEs[mime] {
		return "", fmt.Errorf("%s is not a PNG, JPEG, WebP or GIF image", path)
	}
	return mime, nil
}

func casePageMIME(path string, data []byte) (string, error) {
	ext := strings.ToLower(filepath.Ext(path))
	if (ext != ".html" && ext != ".htm") || !utf8.Valid(data) || strings.ContainsRune(string(data), 0) {
		return "", fmt.Errorf("%s is not an HTML file", path)
	}
	return "text/html; charset=utf-8", nil
}
