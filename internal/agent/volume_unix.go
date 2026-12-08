//go:build unix

package agent

import (
	"fmt"
	"os"
	"syscall"
)

// volumeID identifies the volume that holds path by its device ID.
func volumeID(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", fmt.Errorf("stat %s: no device ID", path)
	}
	return fmt.Sprint(stat.Dev), nil
}
