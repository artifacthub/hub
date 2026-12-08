package repo

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-billy/v5/memfs"
	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/format/pktline"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/protocol/packp"
	"github.com/go-git/go-git/v5/plumbing/protocol/packp/capability"
	"github.com/go-git/go-git/v5/plumbing/storer"
	"github.com/go-git/go-git/v5/plumbing/transport"
	"github.com/go-git/go-git/v5/plumbing/transport/server"
	"github.com/go-git/go-git/v5/storage/memory"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// gitCommit represents a commit of a repository created with
// newGitRepository: the files it contains and, optionally, the tag that points
// to it.
type gitCommit struct {
	files     map[string][]byte
	tag       string
	annotated bool
}

// newGitRepository returns the storage of a git repository with the commits
// provided.
func newGitRepository(t *testing.T, commits ...gitCommit) storer.Storer {
	t.Helper()

	storage := memory.NewStorage()
	fs := memfs.New()
	r, err := git.Init(storage, fs)
	require.NoError(t, err)
	wt, err := r.Worktree()
	require.NoError(t, err)
	author := &object.Signature{Name: "test", Email: "test@example.com", When: time.Unix(0, 0)}
	var previous map[string][]byte
	for _, c := range commits {
		for name := range previous {
			if _, ok := c.files[name]; !ok {
				_, err := wt.Remove(name)
				require.NoError(t, err)
			}
		}
		for name, content := range c.files {
			f, err := fs.Create(name)
			require.NoError(t, err)
			_, err = f.Write(content)
			require.NoError(t, err)
			require.NoError(t, f.Close())
			_, err = wt.Add(name)
			require.NoError(t, err)
		}
		hash, err := wt.Commit("Commit", &git.CommitOptions{Author: author})
		require.NoError(t, err)
		if c.tag != "" {
			var options *git.CreateTagOptions
			if c.annotated {
				options = &git.CreateTagOptions{Tagger: author, Message: c.tag}
			}
			_, err := r.CreateTag(c.tag, hash, options)
			require.NoError(t, err)
		}
		previous = c.files
	}
	return storage
}

// newGitServer starts a server that provides the git repository in the storage
// given over https, at the path /owner/repo, returning its host. The default
// transport is set up to trust the server until the test completes, so tests
// using it cannot run in parallel.
func newGitServer(t *testing.T, repository storer.Storer) string {
	t.Helper()

	endpoint, err := transport.NewEndpoint("/")
	require.NoError(t, err)
	gitServer := server.NewServer(server.MapLoader{endpoint.String(): repository})

	mux := http.NewServeMux()
	mux.HandleFunc("GET /owner/repo/info/refs", func(w http.ResponseWriter, r *http.Request) {
		session, err := gitServer.NewUploadPackSession(endpoint, nil)
		if !assert.NoError(t, err) {
			return
		}
		refs, err := session.AdvertisedReferencesContext(r.Context())
		if !assert.NoError(t, err) {
			return
		}
		refs.Prefix = [][]byte{[]byte("# service=git-upload-pack"), pktline.Flush}
		w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
		assert.NoError(t, refs.Encode(w))
	})
	mux.HandleFunc("POST /owner/repo/git-upload-pack", func(w http.ResponseWriter, r *http.Request) {
		req := packp.NewUploadPackRequest()
		if !assert.NoError(t, req.Decode(r.Body)) {
			return
		}
		session, err := gitServer.NewUploadPackSession(endpoint, nil)
		if !assert.NoError(t, err) {
			return
		}
		w.Header().Set("Content-Type", "application/x-git-upload-pack-result")

		// The server of the git library does not support the requests made to
		// get the last commits only. As the repository has a single commit,
		// they are served as regular ones, after telling the client that the
		// commits requested are the last ones it will get
		if !req.Depth.IsZero() {
			encoder := pktline.NewEncoder(w)
			for _, want := range req.Wants {
				assert.NoError(t, encoder.Encodef("shallow %s\n", want))
			}
			assert.NoError(t, encoder.Flush())
			req.Depth = packp.DepthCommits(0)
			req.Capabilities.Delete(capability.Shallow)
		}
		resp, err := session.UploadPack(r.Context(), req)
		if !assert.NoError(t, err) {
			return
		}
		assert.NoError(t, resp.Encode(w))
	})
	srv := httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)

	// Trust the certificate of the server
	defaultTransport, ok := http.DefaultTransport.(*http.Transport)
	require.True(t, ok)
	tlsConfig := defaultTransport.TLSClientConfig
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	defaultTransport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	t.Cleanup(func() {
		defaultTransport.TLSClientConfig = tlsConfig
		defaultTransport.CloseIdleConnections()
	})

	return strings.TrimPrefix(srv.URL, "https://")
}
