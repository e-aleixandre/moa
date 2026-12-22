package core

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// applyConfigChange returns raw with only the difference between before and
// after applied. before and after are the same document as this version reads
// it, encoded before and after an edit. Whatever raw holds that neither of
// them mentions (a field from a newer version, a typo, a note) stays as it
// is, unless the object holding it was itself removed.
func applyConfigChange(raw, before, after json.RawMessage) (json.RawMessage, error) {
	rawObj, ok := jsonObject(raw)
	if !ok {
		return after, nil
	}
	beforeObj, ok := jsonObject(before)
	if !ok {
		return after, nil
	}
	afterObj, ok := jsonObject(after)
	if !ok {
		return after, nil
	}

	// encoding/json reads "Secret" into the field "secret". Such a key is the
	// known field under another spelling, not an unknown one: keeping both
	// would leave the old value next to the new one.
	for key, value := range rawObj {
		if _, known := beforeObj[key]; known {
			continue
		}
		for field := range beforeObj {
			if !strings.EqualFold(field, key) {
				continue
			}
			if _, both := rawObj[field]; !both {
				rawObj[field] = value
			}
			delete(rawObj, key)
			break
		}
	}

	for key := range beforeObj {
		if _, kept := afterObj[key]; !kept {
			delete(rawObj, key)
		}
	}
	for key, value := range afterObj {
		previous, existed := beforeObj[key]
		if existed && bytes.Equal(previous, value) {
			continue
		}
		if current, inRaw := rawObj[key]; existed && inRaw {
			merged, err := applyConfigChange(current, previous, value)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", key, err)
			}
			value = merged
		}
		rawObj[key] = value
	}
	return json.Marshal(rawObj)
}

func jsonObject(data json.RawMessage) (map[string]json.RawMessage, bool) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, false
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return nil, false
	}
	return obj, true
}
