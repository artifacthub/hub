package repo

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/artifacthub/hub/internal/hub"
	"github.com/artifacthub/hub/internal/limits"
	"github.com/artifacthub/hub/internal/tests"
	"github.com/artifacthub/hub/internal/util"
	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/storer"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseGitURL(t *testing.T) {
	testCases := []struct {
		name        string
		url         string
		expected    *GitURL
		expectError bool
	}{
		{
			name: "github repo without path",
			url:  "https://github.com/user/repo",
			expected: &GitURL{
				RepoBaseURL:  "https://github.com/user/repo",
				WebBaseURL:   "https://github.com/user/repo",
				Host:         "github.com",
				PackagesPath: "",
			},
		},
		{
			name: "github repo with path and trailing slash",
			url:  "https://github.com/user/repo/path/to/packages/",
			expected: &GitURL{
				RepoBaseURL:  "https://github.com/user/repo",
				WebBaseURL:   "https://github.com/user/repo",
				Host:         "github.com",
				PackagesPath: "path/to/packages",
			},
		},
		{
			name: "codeberg repo",
			url:  "https://codeberg.org/k8s-gateway/k8s_gateway",
			expected: &GitURL{
				RepoBaseURL:  "https://codeberg.org/k8s-gateway/k8s_gateway",
				WebBaseURL:   "https://codeberg.org/k8s-gateway/k8s_gateway",
				Host:         "codeberg.org",
				PackagesPath: "",
			},
		},
		{
			name: "sourcehut repo with tilde user",
			url:  "https://git.sr.ht/~user/repo/packages",
			expected: &GitURL{
				RepoBaseURL:  "https://git.sr.ht/~user/repo",
				WebBaseURL:   "https://git.sr.ht/~user/repo",
				Host:         "git.sr.ht",
				PackagesPath: "packages",
			},
		},
		{
			name: "gitlab subgroup repo with .git delimiter",
			url:  "https://gitlab.com/testing-farm/integrations/tekton.git",
			expected: &GitURL{
				RepoBaseURL:  "https://gitlab.com/testing-farm/integrations/tekton.git",
				WebBaseURL:   "https://gitlab.com/testing-farm/integrations/tekton",
				Host:         "gitlab.com",
				PackagesPath: "",
			},
		},
		{
			name: "gitlab subgroup repo with .git delimiter and packages path",
			url:  "https://gitlab.com/MaxIV/kubernetes/mortalgpu.git/assets/kyverno/",
			expected: &GitURL{
				RepoBaseURL:  "https://gitlab.com/MaxIV/kubernetes/mortalgpu.git",
				WebBaseURL:   "https://gitlab.com/MaxIV/kubernetes/mortalgpu",
				Host:         "gitlab.com",
				PackagesPath: "assets/kyverno",
			},
		},
		{
			name: "standard repo with .git delimiter and trailing slash",
			url:  "https://github.com/user/repo.git/",
			expected: &GitURL{
				RepoBaseURL:  "https://github.com/user/repo.git",
				WebBaseURL:   "https://github.com/user/repo",
				Host:         "github.com",
				PackagesPath: "",
			},
		},
		{
			name: "repo name containing .git in middle",
			url:  "https://github.com/user/my.git.repo/packages",
			expected: &GitURL{
				RepoBaseURL:  "https://github.com/user/my.git.repo",
				WebBaseURL:   "https://github.com/user/my.git.repo",
				Host:         "github.com",
				PackagesPath: "packages",
			},
		},
		{
			name: "mixed-case hostname is normalized",
			url:  "https://GitHub.COM/user/repo/path",
			expected: &GitURL{
				RepoBaseURL:  "https://GitHub.COM/user/repo",
				WebBaseURL:   "https://GitHub.COM/user/repo",
				Host:         "github.com",
				PackagesPath: "path",
			},
		},
		{
			name: "self-hosted repo with explicit port",
			url:  "https://git.example.com:8443/team/sub/project.git/packages",
			expected: &GitURL{
				RepoBaseURL:  "https://git.example.com:8443/team/sub/project.git",
				WebBaseURL:   "https://git.example.com:8443/team/sub/project",
				Host:         "git.example.com",
				PackagesPath: "packages",
			},
		},
		{
			name:        "codeberg pages url with single segment",
			url:         "https://k8s-gateway.codeberg.page/k8s_gateway/",
			expectError: true,
		},
		{
			name:        "incomplete url",
			url:         "https://github.com/incomplete",
			expectError: true,
		},
		{
			name:        "http scheme not allowed",
			url:         "http://github.com/user/repo",
			expectError: true,
		},
		{
			name:        "empty name before .git",
			url:         "https://gitlab.com/group/.git",
			expectError: true,
		},
		{
			name:        "empty name before .git in subgroup",
			url:         "https://gitlab.com/group/subgroup/.git",
			expectError: true,
		},
		{
			name:        "query string not allowed",
			url:         "https://github.com/user/repo?ref=main",
			expectError: true,
		},
		{
			name:        "query string after .git not allowed",
			url:         "https://gitlab.com/group/subgroup/repo.git?ref=main",
			expectError: true,
		},
		{
			name:        "invalid char in repo name does not split without slash",
			url:         "https://git.example.org/group/repo+name.git/catalog",
			expectError: true,
		},
		{
			name:        "path traversal in packages path rejected",
			url:         "https://github.com/user/repo/../../etc",
			expectError: true,
		},
		{
			name:        "path traversal after .git rejected",
			url:         "https://gitlab.com/group/subgroup/repo.git/../secret",
			expectError: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := ParseGitURL(tc.url)
			if tc.expectError {
				assert.Error(t, err)
				assert.Nil(t, got)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.expected, got)
		})
	}
}

func TestCloneRepositoryCleanup(t *testing.T) {
	// The temporary directory the repository is cloned into must be removed
	// when the clone operation fails (cancelled context, no network required)
	tmpDir := t.TempDir()
	t.Setenv("TMPDIR", tmpDir)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, _, err := (&Cloner{}).CloneRepository(ctx, &hub.Repository{
		Kind: hub.OPA,
		URL:  "https://github.com/org1/repo1",
	})
	require.Error(t, err)
	entries, err := os.ReadDir(tmpDir)
	require.NoError(t, err)
	assert.Empty(t, entries)
}

func TestCloneRepositoryLimits(t *testing.T) {
	// Not parallel: these tests update the process-wide default transport and
	// the directory used for temporary files
	files := map[string][]byte{
		"README.md":                 []byte("readme"),
		"packages/pkg1/policy.rego": bytes.Repeat([]byte("package pkg1\n"), 1024),
	}

	// clone clones the repository provided using the cloner given, returning
	// the entries left in the directory used for temporary files as well
	clone := func(t *testing.T, cloner *Cloner, repository storer.Storer) (string, string, []os.DirEntry, error) {
		t.Helper()
		return cloneTestRepository(t, cloner, repository, &hub.Repository{Kind: hub.OPA})
	}

	t.Run("repository within the limits is cloned", func(t *testing.T) {
		dir, packagesPath, entries, err := clone(t, &Cloner{}, newGitRepository(t, gitCommit{files: files}))

		require.NoError(t, err)
		assert.Equal(t, "packages", packagesPath)
		assert.Len(t, entries, 1)
		for name, content := range files {
			data, err := os.ReadFile(filepath.Join(dir, name))
			require.NoError(t, err)
			assert.Equal(t, content, data)
		}

		// Nothing else is left in the repository
		entries, err = os.ReadDir(dir)
		require.NoError(t, err)
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		assert.ElementsMatch(t, []string{".git", "README.md", "packages"}, names)
		incoming, err := filepath.Glob(filepath.Join(dir, ".git", "incoming-pack-*"))
		require.NoError(t, err)
		assert.Empty(t, incoming)
	})

	t.Run("repository with a file larger than allowed is not cloned", func(t *testing.T) {
		const maxObjectSize = 16 << 10
		largeFiles := maps.Clone(files)
		largeFiles["assets/demo.bin"] = make([]byte, maxObjectSize+1)

		_, _, entries, err := clone(t, &Cloner{maxObjectSize: maxObjectSize}, newGitRepository(t, gitCommit{files: largeFiles}))

		require.ErrorIs(t, err, ErrGitRepositoryTooLarge)
		assert.Contains(t, err.Error(), expectedObjectTooLargeErr(maxObjectSize+1, maxObjectSize))
		assert.Empty(t, entries)
	})

	t.Run("repository whose files are larger than the size configured is not cloned", func(t *testing.T) {
		// Many files with the same content, which is only received once: the
		// content received fits, but the files do not
		const maxSize = 64 << 10
		duplicatedFiles := make(map[string][]byte)
		for i := range 2 * maxSize / 4096 {
			duplicatedFiles[fmt.Sprintf("file%d", i)] = make([]byte, 4096)
		}
		cfg := viper.New()
		cfg.Set(MaxGitRepositorySizeKey, maxSize)

		_, _, entries, err := clone(t, NewCloner(cfg), newGitRepository(t, gitCommit{files: duplicatedFiles}))

		require.ErrorIs(t, err, ErrGitRepositoryTooLarge)
		require.ErrorIs(t, err, limits.ErrContentTooLarge)
		assert.Empty(t, entries)
	})

	t.Run("repository larger than the size configured is not cloned", func(t *testing.T) {
		cfg := viper.New()
		cfg.Set(MaxGitRepositorySizeKey, 1024)

		_, _, entries, err := clone(t, NewCloner(cfg), newGitRepository(t, gitCommit{files: files}))

		require.ErrorIs(t, err, ErrGitRepositoryTooLarge)
		require.ErrorIs(t, err, limits.ErrContentTooLarge)
		assert.Empty(t, entries)
	})
}

// cloneTestRepository serves the git repository in the storage given and clones
// it using the cloner provided, as if it was the repository of the hub given
// (whose url is set). It returns what the cloner returns and the entries left
// in the directory used for temporary files. Tests using it cannot run in
// parallel.
func cloneTestRepository(
	t *testing.T,
	cloner *Cloner,
	repository storer.Storer,
	r *hub.Repository,
) (string, string, []os.DirEntry, error) {
	t.Helper()
	tmpDir := t.TempDir()
	t.Setenv("TMPDIR", tmpDir)
	r.URL = "https://" + newGitServer(t, repository) + "/owner/repo/packages"

	dir, packagesPath, err := cloner.CloneRepository(context.Background(), r)
	entries, readErr := os.ReadDir(tmpDir)
	require.NoError(t, readErr)
	return dir, packagesPath, entries, err
}

func TestCloneRepositoryTags(t *testing.T) {
	// Not parallel: these tests update the process-wide default transport and
	// the directory used for temporary files
	const maxSize = 64 << 10
	cfg := viper.New()
	cfg.Set(MaxGitRepositorySizeKey, maxSize)
	gitVersioning := []byte(`{"versioning": "git"}`)

	// Many files with the same content, which is only received once: the
	// content received fits in the size allowed, but the files do not
	duplicatedFiles := make(map[string][]byte)
	for i := range 2 * maxSize / 4096 {
		duplicatedFiles[fmt.Sprintf("file%d", i)] = make([]byte, 4096)
	}

	// listTags returns the tags of the repository cloned
	listTags := func(t *testing.T, r *git.Repository) []string {
		t.Helper()
		tags, err := r.Tags()
		require.NoError(t, err)
		var names []string
		require.NoError(t, tags.ForEach(func(ref *plumbing.Reference) error {
			names = append(names, ref.Name().Short())
			return nil
		}))
		return names
	}

	for _, annotated := range []bool{false, true} {
		t.Run(fmt.Sprintf("tags are available when they are used (annotated: %t)", annotated), func(t *testing.T) {
			repository := newGitRepository(t,
				gitCommit{files: map[string][]byte{"task.yaml": []byte("version 1")}, tag: "1.0.0", annotated: annotated},
				gitCommit{files: map[string][]byte{"task.yaml": []byte("version 2")}},
			)

			dir, _, _, err := cloneTestRepository(t, NewCloner(cfg), repository, &hub.Repository{
				Kind: hub.TektonTask,
				Data: gitVersioning,
			})

			require.NoError(t, err)
			data, err := os.ReadFile(filepath.Join(dir, "task.yaml"))
			require.NoError(t, err)
			assert.Equal(t, "version 2", string(data))

			// The repository can be opened and the tag checked out, as it is
			// done when processing it
			r, err := git.PlainOpen(dir)
			require.NoError(t, err)
			require.Equal(t, []string{"1.0.0"}, listTags(t, r))
			ref, err := r.Tag("1.0.0")
			require.NoError(t, err)
			wt, err := r.Worktree()
			require.NoError(t, err)
			require.NoError(t, wt.Checkout(&git.CheckoutOptions{Hash: ref.Hash()}))
			data, err = os.ReadFile(filepath.Join(dir, "task.yaml"))
			require.NoError(t, err)
			assert.Equal(t, "version 1", string(data))
		})

		t.Run(fmt.Sprintf("tag with files larger than allowed (annotated: %t)", annotated), func(t *testing.T) {
			// The branch is fine, but the tag would not fit when checked out
			repository := newGitRepository(t,
				gitCommit{files: duplicatedFiles, tag: "1.0.0", annotated: annotated},
				gitCommit{files: map[string][]byte{"task.yaml": []byte("version 2")}},
			)

			_, _, entries, err := cloneTestRepository(t, NewCloner(cfg), repository, &hub.Repository{
				Kind: hub.TektonTask,
				Data: gitVersioning,
			})

			require.ErrorIs(t, err, ErrGitRepositoryTooLarge)
			require.ErrorIs(t, err, limits.ErrContentTooLarge)
			assert.Empty(t, entries)
		})
	}

	t.Run("tags are not fetched when they are not used", func(t *testing.T) {
		// The tag would not fit, but it is not needed
		repository := newGitRepository(t,
			gitCommit{files: duplicatedFiles, tag: "1.0.0"},
			gitCommit{files: map[string][]byte{"policy.rego": []byte("package pkg1")}},
		)

		for _, r := range []*hub.Repository{
			{Kind: hub.OPA},
			{Kind: hub.TektonTask},
			{Kind: hub.TektonTask, Data: []byte(`{"versioning": "directory"}`)},
		} {
			dir, _, _, err := cloneTestRepository(t, NewCloner(cfg), repository, r)

			require.NoError(t, err)
			gr, err := git.PlainOpen(dir)
			require.NoError(t, err)
			assert.Empty(t, listTags(t, gr))
		}
	})
}

func TestCloneRepositoryRestricted(t *testing.T) {
	// Not parallel: this test updates the process-wide default transports
	repository := newGitRepository(t, gitCommit{files: map[string][]byte{"README.md": []byte("readme")}})

	// The server is local, and connections to local addresses are restricted
	tests.PreserveDefaultTransports(t)
	require.NoError(t, util.SetupDefaultTransports(true))
	_, _, entries, err := cloneTestRepository(t, &Cloner{}, repository, &hub.Repository{Kind: hub.OPA})

	require.ErrorIs(t, err, util.ErrRestrictedConnection)
	assert.Empty(t, entries)
}

func TestUsesTags(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name     string
		r        *hub.Repository
		expected bool
	}{
		{"tekton task versioned with git", &hub.Repository{Kind: hub.TektonTask, Data: []byte(`{"versioning": "git"}`)}, true},
		{"tekton pipeline versioned with git", &hub.Repository{Kind: hub.TektonPipeline, Data: []byte(`{"versioning": "git"}`)}, true},
		{"tekton stepaction versioned with git", &hub.Repository{Kind: hub.TektonStepAction, Data: []byte(`{"versioning": "git"}`)}, true},
		{"tekton task versioned with directories", &hub.Repository{Kind: hub.TektonTask, Data: []byte(`{"versioning": "directory"}`)}, false},
		{"tekton task with no data", &hub.Repository{Kind: hub.TektonTask}, false},
		{"tekton task with invalid data", &hub.Repository{Kind: hub.TektonTask, Data: []byte(`{`)}, false},
		{"tekton task with null data", &hub.Repository{Kind: hub.TektonTask, Data: []byte(`null`)}, false},
		{"other kind", &hub.Repository{Kind: hub.OPA, Data: []byte(`{"versioning": "git"}`)}, false},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tc.expected, usesTags(tc.r))
		})
	}
}

func TestNewCloner(t *testing.T) {
	t.Parallel()

	assert.Equal(t, int64(DefaultMaxGitRepositorySize), NewCloner(nil).maxSize)
	assert.Equal(t, int64(DefaultMaxGitRepositorySize), NewCloner(viper.New()).maxSize)
	cfg := viper.New()
	cfg.Set(MaxGitRepositorySizeKey, 1024)
	assert.Equal(t, int64(1024), NewCloner(cfg).maxSize)
}
