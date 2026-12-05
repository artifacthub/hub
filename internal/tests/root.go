package tests

import (
	"os"
	"testing"
)

// OpenRoot opens the directory provided as a root, which will be closed once
// the test has finished.
func OpenRoot(t *testing.T, dir string) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("error opening root %s: %v", dir, err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return root
}
