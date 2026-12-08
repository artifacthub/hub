package repo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/artifacthub/hub/internal/hub"
	"github.com/artifacthub/hub/internal/limits"
	"github.com/go-git/go-billy/v5/osfs"
	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/cache"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/storer"
	"github.com/go-git/go-git/v5/plumbing/transport/http"
	"github.com/go-git/go-git/v5/storage/filesystem"
	"github.com/spf13/viper"
)

const (
	// DefaultBranch represents the branch used by default when cloning a
	// repository if no branch has been configured on it.
	DefaultBranch = "master"
)

// GitURL represents the parsed components of an HTTPS git repository URL.
type GitURL struct {
	RepoBaseURL  string
	WebBaseURL   string
	Host         string
	PackagesPath string
}

// ParseGitURL parses an HTTPS git repository URL into its base clone URL,
// web base URL (without trailing .git), host, and optional packages path.
func ParseGitURL(rawURL string) (*GitURL, error) {
	matches := gitRepoWithDotGitURLRE.FindStringSubmatch(rawURL)
	if len(matches) < 3 {
		matches = GitRepoURLRE.FindStringSubmatch(rawURL)
	}
	if len(matches) < 3 {
		return nil, fmt.Errorf("invalid repository url")
	}

	// Reject dot or .git segments anywhere in the path to prevent traversal
	// and malformed repository names.
	urlPath := strings.TrimPrefix(rawURL, "https://")
	if idx := strings.Index(urlPath, "/"); idx >= 0 {
		for _, seg := range strings.Split(urlPath[idx+1:], "/") {
			if seg == "." || seg == ".." || seg == ".git" {
				return nil, fmt.Errorf("invalid repository url")
			}
		}
	}

	var packagesPath string
	if len(matches) == 4 {
		packagesPath = strings.Trim(matches[3], "/")
	}

	return &GitURL{
		RepoBaseURL:  matches[1],
		WebBaseURL:   strings.TrimSuffix(matches[1], ".git"),
		Host:         strings.ToLower(matches[2]),
		PackagesPath: packagesPath,
	}, nil
}

// Cloner is a hub.RepositoryCloner implementation. Repositories that exceed the
// limits allowed are not cloned: the size of the repository, which can be set in
// the configuration, and the size and the number of the objects it contains.
type Cloner struct {
	maxSize       int64
	maxObjectSize int64
}

// NewCloner creates a new Cloner instance, which does not clone repositories
// larger than the limit set in the configuration provided.
func NewCloner(cfg *viper.Viper) *Cloner {
	return &Cloner{
		maxSize: limits.Get(cfg, MaxGitRepositorySizeKey, DefaultMaxGitRepositorySize),
	}
}

// CloneRepository implements the hub.RepositoryCloner interface.
func (c *Cloner) CloneRepository(ctx context.Context, r *hub.Repository) (string, string, error) {
	// Parse repository url
	gitURL, err := ParseGitURL(r.URL)
	if err != nil {
		return "", "", err
	}

	// Clone git repository
	tmpDir, err := os.MkdirTemp("", "artifact-hub")
	if err != nil {
		return "", "", fmt.Errorf("error creating temp dir: %w", err)
	}
	cloneOptions := &git.CloneOptions{
		URL:           gitURL.RepoBaseURL,
		ReferenceName: plumbing.NewBranchReferenceName(GetBranch(r)),
		SingleBranch:  true,
		Depth:         1,
		Tags:          git.NoTags,
	}
	if usesTags(r) {
		cloneOptions.Tags = git.AllTags
	}
	if r.AuthPass != "" {
		cloneOptions.Auth = &http.BasicAuth{
			Username: "artifact-hub",
			Password: r.AuthPass,
		}
	}
	maxSize := limits.OrDefault(c.maxSize, DefaultMaxGitRepositorySize)
	maxObjectSize := limits.OrDefault(c.maxObjectSize, maxGitObjectSize)
	if err := clone(ctx, tmpDir, cloneOptions, maxSize, maxObjectSize); err != nil {
		_ = os.RemoveAll(tmpDir)
		return "", "", err
	}

	return tmpDir, gitURL.PackagesPath, nil
}

// usesTags checks if the tags of the repository provided are used to process
// it, which is only the case of the Tekton repositories whose versions are
// git tags.
func usesTags(r *hub.Repository) bool {
	switch r.Kind {
	case hub.TektonTask, hub.TektonPipeline, hub.TektonStepAction:
		var data *hub.TektonData
		if err := json.Unmarshal(r.Data, &data); err != nil || data == nil {
			return false
		}
		return data.Versioning == hub.TektonGitBasedVersioning
	default:
		return false
	}
}

// clone clones a git repository into the directory provided, like
// git.PlainCloneContext does, unless it exceeds the limits allowed. The maximum
// size provided applies to the data received, to the sum of the sizes of the
// objects in the repository, and to the sum of the sizes of its files.
func clone(ctx context.Context, dir string, options *git.CloneOptions, maxSize, maxObjectSize int64) error {
	// Get the content of the repository, using a storage that checks it
	// before processing it
	worktreeFS := osfs.New(dir)
	gitDir, err := worktreeFS.Chroot(git.GitDirName)
	if err != nil {
		return err
	}
	fetch := &gitFetch{}
	ctx = withGitFetch(ctx, fetch)
	storage := &limitedStorage{
		Storage: filesystem.NewStorageWithOptions(
			gitDir,
			cache.NewObjectLRUDefault(),
			filesystem.Options{LargeObjectThreshold: maxGitLargeObjectThreshold},
		),
		ctx:           ctx,
		fetch:         fetch,
		maxSize:       maxSize,
		maxObjectSize: maxObjectSize,
	}
	fetchOptions := *options
	fetchOptions.NoCheckout = true
	r, err := git.CloneContext(ctx, storage, worktreeFS, &fetchOptions)
	if err != nil {
		return err
	}

	// Check the files of all the commits received, as any of them can be
	// checked out later. Files can be many times larger than the content
	// received, as each object can be used by any number of them
	if err := checkReferences(ctx, r, storage, maxSize); err != nil {
		return err
	}

	// Write the files of the repository. This cannot be interrupted, so the
	// context is checked before and after doing it
	head, err := r.Head()
	if err != nil {
		return err
	}
	worktree, err := r.Worktree()
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := worktree.Reset(&git.ResetOptions{
		Mode:   git.MergeReset,
		Commit: head.Hash(),
	}); err != nil {
		return err
	}
	return ctx.Err()
}

// checkReferences checks that the files of the commits the references of the
// repository provided point to (branches and tags) are within the limits
// allowed. See treeChecker for more details.
func checkReferences(ctx context.Context, r *git.Repository, s storer.EncodedObjectStorer, maxSize int64) error {
	refs, err := r.References()
	if err != nil {
		return err
	}
	defer refs.Close()

	checker := newTreeChecker(ctx, s, maxSize)
	return refs.ForEach(func(ref *plumbing.Reference) error {
		if ref.Type() != plumbing.HashReference {
			return nil
		}
		commit, err := resolveCommit(r, ref.Hash())
		if err != nil {
			return err
		}
		if commit == nil {
			return nil
		}
		return checker.check(commit.TreeHash)
	})
}

// resolveCommit returns the commit that would be checked out for the hash
// provided, which can be the hash of a commit or the hash of an annotated tag
// pointing to one. It returns nil when there is no such commit.
func resolveCommit(r *git.Repository, hash plumbing.Hash) (*object.Commit, error) {
	commit, err := r.CommitObject(hash)
	if errors.Is(err, plumbing.ErrObjectNotFound) {
		tag, tagErr := r.TagObject(hash)
		if errors.Is(tagErr, plumbing.ErrObjectNotFound) {
			return nil, nil
		}
		if tagErr != nil {
			return nil, tagErr
		}
		commit, err = r.CommitObject(tag.Target)
		if errors.Is(err, plumbing.ErrObjectNotFound) {
			return nil, nil
		}
	}
	return commit, err
}

// EscapeURLPath percent-encodes each path segment while preserving slash
// separators.
func EscapeURLPath(p string) string {
	segments := strings.Split(p, "/")
	for i, seg := range segments {
		segments[i] = url.PathEscape(seg)
	}
	return strings.Join(segments, "/")
}

// GetBranch returns the branch configured in the repository or the default one
// if none was provided.
func GetBranch(r *hub.Repository) string {
	branch := r.Branch
	if branch == "" {
		branch = DefaultBranch
	}
	return branch
}
