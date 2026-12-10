package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// readCursorSuffix names the sidecar holding how far the user has read a
// session. It is deliberately not ".json": the store lists every "*.json" in
// its directory as a transcript.
const readCursorSuffix = ".read"

type readCursorFile struct {
	MsgID   string    `json:"msg_id"`
	Updated time.Time `json:"updated"`
}

// LoadReadCursor returns the id of the last message the user has read in
// session id, stored in dir. ok is false when the session has never had a
// cursor (it predates them); an empty msgID with ok true means nothing has
// been read yet.
func LoadReadCursor(dir, id string) (msgID string, ok bool, err error) {
	if err := ValidateID(id); err != nil {
		return "", false, err
	}
	data, err := os.ReadFile(readCursorPath(dir, id))
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	var file readCursorFile
	if err := json.Unmarshal(data, &file); err != nil {
		// A torn or foreign file is treated like a missing one: the cursor is
		// a convenience, and the caller re-seeds it.
		return "", false, nil
	}
	return file.MsgID, true, nil
}

// SaveReadCursor durably replaces session id's read cursor in dir. Ordering is
// the caller's job: this only writes.
func SaveReadCursor(dir, id, msgID string) error {
	if err := ValidateID(id); err != nil {
		return err
	}
	data, err := json.Marshal(readCursorFile{MsgID: msgID, Updated: time.Now().UTC()})
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+id+".read-*.tmp")
	if err != nil {
		return fmt.Errorf("read cursor: %w", err)
	}
	tmpPath := tmp.Name()
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmpPath, readCursorPath(dir, id))
	}
	if err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("read cursor: %w", err)
	}
	return nil
}

// RemoveReadCursor deletes session id's read cursor from dir, if any.
func RemoveReadCursor(dir, id string) error {
	if err := os.Remove(readCursorPath(dir, id)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func readCursorPath(dir, id string) string {
	return filepath.Join(dir, id+readCursorSuffix)
}
