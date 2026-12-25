//go:build !linux && !darwin

package app

import "os"

// Without a reliable change time, verify content instead of trusting mtime.
func changeTime(os.FileInfo) int64 { return 0 }
