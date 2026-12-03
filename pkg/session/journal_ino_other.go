//go:build !unix

package session

import "os"

func fileIno(os.FileInfo) uint64 { return 0 }
