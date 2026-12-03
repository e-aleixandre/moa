//go:build !linux && !darwin

package recall

import "errors"

// freeFraction is unknown here; the index is then written without the check.
func freeFraction(string) (float64, error) {
	return 0, errors.New("free disk space unknown on this platform")
}
