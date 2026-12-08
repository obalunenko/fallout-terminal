//go:build !unix

package agent

import (
	"os"
	"path/filepath"
	"strings"
)

// volumeID identifies the volume that holds path by its volume name, such
// as the drive letter on Windows.
func volumeID(path string) (string, error) {
	if _, err := os.Stat(path); err != nil {
		return "", err
	}
	return strings.ToUpper(filepath.VolumeName(path)), nil
}
