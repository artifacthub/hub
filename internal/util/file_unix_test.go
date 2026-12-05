//go:build unix

package util

import (
	"path/filepath"
	"syscall"
	"testing"

	"github.com/artifacthub/hub/internal/tests"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadFileNamedPipe(t *testing.T) {
	t.Parallel()

	// Setup a root directory containing a named pipe
	rootPath := t.TempDir()
	require.NoError(t, syscall.Mkfifo(filepath.Join(rootPath, "pipe"), 0o600))

	// Reading it must fail right away (opening it would block)
	_, err := ReadFile(tests.OpenRoot(t, rootPath), "pipe")
	assert.ErrorIs(t, err, ErrNotRegularFile)
}
