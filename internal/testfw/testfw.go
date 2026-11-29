// Package testfw lets tests that need vendor firmware images skip when the images aren't present.
// The images aren't part of the repository; see firmwares/firmwares.txt.
package testfw

import (
	"os"
	"testing"
)

// Require skips the test if the firmware image at path doesn't exist.
func Require(t testing.TB, path string) {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		t.Skipf("firmware image %s not available (see firmwares/firmwares.txt): %v", path, err)
	}
}

// Available reports whether the firmware image at path exists.
func Available(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
