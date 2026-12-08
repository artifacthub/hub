package util

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/artifacthub/hub/internal/tests"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadFile(t *testing.T) {
	t.Parallel()

	// Setup a root directory with some files and links, as well as a secret
	// file located outside of it, simulating the layout Kubernetes uses to
	// mount secrets (dir/..data -> dir/..timestamp)
	tmpDir := t.TempDir()
	rootPath := filepath.Join(tmpDir, "root")
	secretPath := filepath.Join(tmpDir, "secret")
	require.NoError(t, os.MkdirAll(filepath.Join(rootPath, "pkg"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(secretPath, "..timestamp"), 0o755))
	writeFile := func(name, content string) {
		require.NoError(t, os.WriteFile(filepath.Join(tmpDir, name), []byte(content), 0o600))
	}
	writeFile("root/file.txt", "content")
	writeFile("root/pkg/file.txt", "pkg content")
	writeFile("secret/..timestamp/secret.txt", "secret")
	symlink := func(target, name string) {
		require.NoError(t, os.Symlink(target, filepath.Join(tmpDir, name)))
	}
	symlink("..timestamp", "secret/..data")
	symlink("../file.txt", "root/pkg/link-inside")
	symlink("../pkg", "root/pkg/dir-link-inside")
	symlink("../../secret/..data/secret.txt", "root/pkg/link-outside")
	symlink("../../secret", "root/pkg/dir-link-outside")
	symlink(filepath.Join(rootPath, "file.txt"), "root/pkg/absolute-link")
	symlink("not-exists", "root/pkg/broken-link")
	for name, size := range map[string]int64{"max-size": MaxFileSize, "too-large": MaxFileSize + 1} {
		f, err := os.Create(filepath.Join(rootPath, name))
		require.NoError(t, err)
		require.NoError(t, f.Truncate(size))
		require.NoError(t, f.Close())
	}
	root := tests.OpenRoot(t, rootPath)

	t.Run("allowed", func(t *testing.T) {
		t.Parallel()

		testCases := []struct {
			desc            string
			name            string
			expectedContent string
		}{
			{"regular file", "file.txt", "content"},
			{"regular file in subdirectory", "pkg/file.txt", "pkg content"},
			{"parent directory inside the root", "pkg/../file.txt", "content"},
			{"link to file inside the root", "pkg/link-inside", "content"},
			{"link to directory inside the root", "pkg/dir-link-inside/file.txt", "pkg content"},
		}
		for _, tc := range testCases {
			t.Run(tc.desc, func(t *testing.T) {
				t.Parallel()
				content, err := ReadFile(root, tc.name)
				require.NoError(t, err)
				assert.Equal(t, tc.expectedContent, string(content))
			})
		}
	})

	t.Run("not allowed", func(t *testing.T) {
		t.Parallel()

		testCases := []struct {
			desc string
			name string
		}{
			{"parent directory outside the root", "../secret/..data/secret.txt"},
			{"parent directory outside the root from subdirectory", "pkg/../../secret/..data/secret.txt"},
			{"absolute path", filepath.Join(secretPath, "..data", "secret.txt")},
			{"link to file outside the root", "pkg/link-outside"},
			{"link to directory outside the root", "pkg/dir-link-outside/..data/secret.txt"},
			{"absolute link", "pkg/absolute-link"},
		}
		for _, tc := range testCases {
			t.Run(tc.desc, func(t *testing.T) {
				t.Parallel()
				content, err := ReadFile(root, tc.name)
				assert.Error(t, err)
				assert.Nil(t, content)
			})
		}
	})

	t.Run("file not found", func(t *testing.T) {
		t.Parallel()
		for _, name := range []string{"not-exists", "pkg/broken-link"} {
			_, err := ReadFile(root, name)
			assert.ErrorIs(t, err, os.ErrNotExist)
		}
	})

	t.Run("not a regular file", func(t *testing.T) {
		t.Parallel()
		for _, name := range []string{".", "pkg", "pkg/dir-link-inside"} {
			_, err := ReadFile(root, name)
			assert.ErrorIs(t, err, ErrNotRegularFile)
		}
	})

	t.Run("file size limit", func(t *testing.T) {
		t.Parallel()
		content, err := ReadFile(root, "max-size")
		require.NoError(t, err)
		assert.Len(t, content, MaxFileSize)
		_, err = ReadFile(root, "too-large")
		assert.ErrorIs(t, err, ErrFileTooLarge)
		assert.Contains(t, err.Error(), "limit: 10485760 bytes")
	})
}

func TestReadFirstFile(t *testing.T) {
	t.Parallel()

	// Setup a root directory with a file and a directory
	rootPath := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(rootPath, "file.yaml"), []byte("content"), 0o600))
	require.NoError(t, os.Mkdir(filepath.Join(rootPath, "dir.yml"), 0o755))
	root := tests.OpenRoot(t, rootPath)

	testCases := []struct {
		desc            string
		names           []string
		expectedContent string
		expectedErr     error
	}{
		{"first file read", []string{"file.yaml", "not-exists"}, "content", nil},
		{"first file not found, second one read", []string{"not-exists", "file.yaml"}, "content", nil},
		{"first file cannot be read, second one read", []string{"dir.yml", "file.yaml"}, "content", nil},
		{"no file found", []string{"not-exists.yml", "not-exists.yaml"}, "", os.ErrNotExist},
		{"first file cannot be read, second one not found", []string{"dir.yml", "not-exists"}, "", ErrNotRegularFile},
		{"first file not found, second one cannot be read", []string{"not-exists", "dir.yml"}, "", ErrNotRegularFile},
	}
	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			t.Parallel()
			content, err := ReadFirstFile(root, tc.names...)
			if tc.expectedErr != nil {
				assert.ErrorIs(t, err, tc.expectedErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.expectedContent, string(content))
		})
	}
}
