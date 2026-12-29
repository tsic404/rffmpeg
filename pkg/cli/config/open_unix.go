//go:build unix

package config

import (
	"os"
	"syscall"
)

// openConfigFile avoids blocking on a FIFO before fstat can reject it as a
// non-regular config candidate.
func openConfigFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}
