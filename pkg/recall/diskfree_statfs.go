//go:build linux || darwin

package recall

import "syscall"

// freeFraction is the share of the filesystem holding dir that is available
// to this user.
func freeFraction(dir string) (float64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	if st.Blocks == 0 {
		return 1, nil
	}
	return float64(st.Bavail) / float64(st.Blocks), nil
}
