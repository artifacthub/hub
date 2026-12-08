package oci

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	ggcrremote "github.com/google/go-containerregistry/pkg/v1/remote"
	ggcrtypes "github.com/google/go-containerregistry/pkg/v1/types"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	csoci "github.com/sigstore/cosign/v3/pkg/oci"
	csremote "github.com/sigstore/cosign/v3/pkg/oci/remote"
	cstypes "github.com/sigstore/cosign/v3/pkg/types"
	"github.com/spf13/viper"
	oraserdef "oras.land/oras-go/v2/errdef"
	orasremote "oras.land/oras-go/v2/registry/remote"
	orasauth "oras.land/oras-go/v2/registry/remote/auth"

	"github.com/artifacthub/hub/internal/httpw"
	"github.com/artifacthub/hub/internal/hub"
	"github.com/artifacthub/hub/internal/limits"
)

const (
	// Cosign represents the cosign signature kind.
	Cosign = "cosign"

	// cosignSigArtifactType is the OCI 1.1 artifact type that cosign uses
	// when attaching signatures via the referrers API.
	cosignSigArtifactType = "application/vnd.dev.cosign.artifact.sig.v1+json"

	// contentDigestHeader is the header registries use to return the digest of
	// a manifest.
	contentDigestHeader = "Docker-Content-Digest"

	// maxIndexDepth is the maximum number of levels of indexes walked while
	// looking for a layer, including the index referenced.
	maxIndexDepth = 3

	// maxManifestEntries is the maximum number of entries (manifests in an
	// index, or layers in a manifest) allowed in each of the manifests and
	// indexes read while looking for a layer.
	maxManifestEntries = 512

	// maxManifestSize is the maximum size allowed for the manifests and indexes
	// read while looking for a layer. It matches the limit the registry client
	// applies to other metadata.
	maxManifestSize = 4 << 20

	// maxManifestsFetched is the maximum number of manifests and indexes
	// fetched while looking for a layer, not including the one referenced.
	maxManifestsFetched = 64

	// maxRedirects is the maximum number of redirects allowed per request. The
	// registry client replaces the limit set by default in the http client.
	maxRedirects = 10

	// maxTagLength is the maximum length of a tag, as defined in the OCI
	// distribution specification.
	maxTagLength = 128

	// maxTags is the maximum number of tags accepted when listing the tags of
	// a repository.
	maxTags = 10000

	// maxTagsPages is the maximum number of pages requested when listing the
	// tags of a repository, as registries decide how many tags each page has.
	maxTagsPages = 1000

	// maxTagsPageSize is the maximum size allowed for each of the pages
	// received when listing the tags of a repository. It is larger than the
	// tags allowed would need, as some registries include more information in
	// them, but not much larger: a page is processed before its tags can be
	// counted.
	maxTagsPageSize = 8 << 20
)

var (
	// ErrArtifactNotFound indicates that the requested artifact was not found
	// in the registry.
	ErrArtifactNotFound = errors.New("artifact not found")

	// ErrArtifactTooComplex indicates that the manifests of an OCI artifact
	// exceed the limits allowed when looking for a layer in them.
	ErrArtifactTooComplex = errors.New("artifact too complex")

	// ErrLayerNotFound indicates that the requested layer was not found in the
	// OCI artifact provided.
	ErrLayerNotFound = errors.New("layer not found")

	// ErrTooManyTags indicates that a repository has more tags than the ones
	// that can be listed.
	ErrTooManyTags = errors.New("too many tags")

	// dockerHubRE is a regexp used to check if the registry used is the Docker
	// Hub.
	dockerHubRE = regexp.MustCompile(`^(.*\.)?docker\.io$`)

	// metadataPathRE is a regexp used to identify the requests made to a
	// registry to get manifests, indexes, lists of tags and referrers, based on
	// their path. Blobs are requested using a different path.
	metadataPathRE = regexp.MustCompile(`^/v2/.+/((manifests|referrers)/[^/]+|tags/list)$`)
)

// registryRepository abstracts the authenticated remote repository operations
// used by the OCI helpers so they can share one access pattern and be tested
// without talking to a live registry.
type registryRepository interface {
	Fetch(ctx context.Context, target ocispec.Descriptor) (io.ReadCloser, error)
	FetchReference(ctx context.Context, reference string) (ocispec.Descriptor, io.ReadCloser, error)
}

// registryRepositoryFactory creates remote repositories configured for a
// specific OCI reference.
type registryRepositoryFactory func(
	ref name.Reference,
	username string,
	password string,
) (registryRepository, error)

// Puller is a hub.OCIPuller implementation.
type Puller struct {
	cfg           *viper.Viper
	newRepository registryRepositoryFactory
}

// NewPuller creates a new Puller instance.
func NewPuller(cfg *viper.Viper) *Puller {
	return &Puller{
		cfg: cfg,
		newRepository: func(
			ref name.Reference,
			username string,
			password string,
		) (registryRepository, error) {
			return newRegistryRepository(cfg, ref, username, password)
		},
	}
}

// PullLayer pulls the first layer of the media type provided from the OCI
// artifact at the given reference. The layer is kept in memory, so it is not
// pulled when it is larger than the maximum size provided.
func (p *Puller) PullLayer(
	ctx context.Context,
	imageRef,
	mediaType,
	username,
	password string,
	maxSize int64,
) (ocispec.Descriptor, []byte, error) {
	// Parse the reference of the requested artifact
	ref, err := name.ParseReference(imageRef)
	if err != nil {
		return ocispec.Descriptor{}, nil, err
	}

	// Build a repository client for the requested artifact
	repo, err := p.newRepository(ref, username, password)
	if err != nil {
		return ocispec.Descriptor{}, nil, err
	}

	// Load the root artifact document so its graph can be inspected
	manifestDesc, manifestReader, err := repo.FetchReference(ctx, ref.Identifier())
	if err != nil {
		return ocispec.Descriptor{}, nil, translateRegistryError(err)
	}
	defer manifestReader.Close()

	if err := checkDescriptorSize(manifestDesc, "manifest", maxManifestSize); err != nil {
		return ocispec.Descriptor{}, nil, err
	}
	manifestData, err := readDescriptorData(manifestReader, "manifest", maxManifestSize)
	if err != nil {
		return ocispec.Descriptor{}, nil, err
	}

	// Walk the artifact graph until the requested layer is found
	finder := &layerFinder{
		repo:      repo,
		mediaType: mediaType,
		maxSize:   maxSize,
		visited:   make(map[string]struct{}),
	}
	finder.visit(manifestDesc)
	return finder.find(ctx, manifestDesc, manifestData, 0)
}

// SignatureChecker is a hub.OCISignatureChecker implementation.
type SignatureChecker struct {
	cfg             *viper.Viper
	getManifest     func(ref name.Reference, opts ...ggcrremote.Option) (*v1.Manifest, error)
	getReferrers    func(d name.Digest, artifactType string, opts ...csremote.Option) (*v1.IndexManifest, error)
	getSignedEntity func(ref name.Reference, options ...csremote.Option) (csoci.SignedEntity, error)
}

// NewSignatureChecker creates a new SignatureChecker instance.
func NewSignatureChecker(cfg *viper.Viper) *SignatureChecker {
	return &SignatureChecker{
		cfg: cfg,
		getManifest: func(ref name.Reference, opts ...ggcrremote.Option) (*v1.Manifest, error) {
			img, err := ggcrremote.Image(ref, opts...)
			if err != nil {
				return nil, err
			}
			return img.Manifest()
		},
		getReferrers:    csremote.Referrers,
		getSignedEntity: csremote.SignedEntity,
	}
}

// HasCosignSignature checks if the OCI artifact identified by the reference
// provided has a cosign (sigstore) signature.
func (c *SignatureChecker) HasCosignSignature(
	ctx context.Context,
	ref,
	username,
	password string,
) (bool, error) {
	// Parse the reference of the requested artifact
	artifactRef, err := name.ParseReference(ref)
	if err != nil {
		return false, err
	}

	// Prepare remote options for registry access
	options := PrepareRemoteOptions(ctx, c.cfg, artifactRef, username, password)

	// Resolve the signed entity via cosign's high-level API
	se, err := c.getSignedEntity(artifactRef, csremote.WithRemoteOptions(options...))
	if err != nil {
		var enf *csremote.EntityNotFoundError
		if errors.As(err, &enf) {
			return false, nil
		}
		return false, err
	}

	// Check whether any cosign signatures are attached using cosign's
	// tag-based discovery
	sigs, err := se.Signatures()
	if err != nil {
		return false, err
	}
	sl, err := sigs.Get()
	if err != nil {
		return false, err
	}
	if len(sl) > 0 {
		return true, nil
	}

	// Check whether any cosign signatures are attached via the OCI
	// referrers API
	h, err := se.Digest()
	if err != nil {
		return false, err
	}
	d := artifactRef.Context().Digest(h.String())
	csOptions := []csremote.Option{csremote.WithRemoteOptions(options...)}
	idx, err := c.getReferrers(d, "", csOptions...)
	if err != nil {
		return false, err
	}
	for _, m := range idx.Manifests {
		// Old experimental cosign referrers format
		if m.ArtifactType == cosignSigArtifactType {
			return true, nil
		}

		// For referrers with a non-empty artifact type, fetch the
		// manifest to check if it's a cosign signature stored in
		// the new sigstore bundle format
		if m.ArtifactType != "" {
			referrerRef := artifactRef.Context().Digest(m.Digest.String())
			manifest, err := c.getManifest(referrerRef, options...)
			if err != nil {
				return false, err
			}
			if manifest.Annotations[csremote.BundlePredicateType] == cstypes.CosignSignPredicateType {
				return true, nil
			}
		}
	}
	return false, nil
}

// TagsGetter provides a mechanism to get all the version tags available for
// a given repository in a OCI registry. Tags that aren't valid semver versions
// will be filtered out.
type TagsGetter struct {
	cfg *viper.Viper
}

// NewTagsGetter creates a new TagsGetter instance.
func NewTagsGetter(cfg *viper.Viper) *TagsGetter {
	return &TagsGetter{
		cfg: cfg,
	}
}

// Tags returns a list with the tags available for the provided repository.
func (tg *TagsGetter) Tags(
	ctx context.Context,
	r *hub.Repository,
	onlySemver bool,
	restorePlusSign bool,
) ([]string, error) {
	ref, err := name.ParseReference(strings.TrimPrefix(r.URL, hub.RepositoryOCIPrefix))
	if err != nil {
		return nil, err
	}
	options := PrepareRemoteOptions(ctx, tg.cfg, ref, r.AuthUser, r.AuthPass)
	tags, err := listTags(ctx, ref.Context(), options)
	if err != nil {
		return nil, err
	}

	// Filter and sort semver tags when requested
	if onlySemver {
		var semverTags []string
		for _, tag := range tags {
			if restorePlusSign {
				// See https://github.com/helm/helm/blob/14d0c13e9eefff5b4a1b511cf50643529692ec94/pkg/registry/client.go#L45C8-L50
				tag = strings.Replace(tag, "_", "+", 1)
			}
			if _, err := semver.NewVersion(tag); err == nil {
				semverTags = append(semverTags, tag)
			}
		}
		sort.Slice(semverTags, func(i, j int) bool {
			vi, _ := semver.NewVersion(semverTags[i])
			vj, _ := semver.NewVersion(semverTags[j])
			return vj.LessThan(vi)
		})
		tags = semverTags
	}
	return tags, nil
}

// listTags returns the tags of the repository provided. Tags are requested page
// by page, and the registry decides how many tags there are, how long they are
// and how they are split in pages, so all of that is limited.
func listTags(ctx context.Context, repo name.Repository, options []ggcrremote.Option) ([]string, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	// The registry also decides the url of each page, so the size of all the
	// responses is limited, no matter what they look like
	options = append(slices.Clip(options), ggcrremote.WithTransport(newRegistryTransport(nil, maxTagsPageSize)))
	puller, err := ggcrremote.NewPuller(options...)
	if err != nil {
		return nil, err
	}
	lister, err := puller.Lister(ctx, repo)
	if err != nil {
		return nil, err
	}
	tags := []string{}
	for pages := 0; lister.HasNext(); pages++ {
		if pages == maxTagsPages {
			return nil, fmt.Errorf("%w: too many pages (limit: %d)", ErrTooManyTags, maxTagsPages)
		}
		page, err := lister.Next(ctx)
		if err != nil {
			return nil, err
		}
		if len(page.Tags) > maxTags-len(tags) {
			return nil, fmt.Errorf("%w (limit: %d)", ErrTooManyTags, maxTags)
		}
		for _, tag := range page.Tags {
			if len(tag) > maxTagLength {
				return nil, fmt.Errorf("invalid tag: longer than %d characters", maxTagLength)
			}
		}
		tags = append(tags, page.Tags...)
	}
	return tags, nil
}

// PrepareRemoteOptions prepares some options used to interact with a remote
// registry. Callers must not override the transport, as that would remove the
// protections in registryTransport, unless they replace it with another one
// created with newRegistryTransport.
func PrepareRemoteOptions(
	ctx context.Context,
	cfg *viper.Viper,
	ref name.Reference,
	username,
	password string,
) []ggcrremote.Option {
	// Setup remote options
	options := []ggcrremote.Option{
		ggcrremote.WithTransport(newRegistryTransport(nil, 0)),
		ggcrremote.WithUserAgent(httpw.UserAgent),
	}
	if ctx != nil {
		options = append(options, ggcrremote.WithContext(ctx))
	}

	// Add authentication credentials
	username, password = prepareRegistryCredentials(cfg, ref, username, password)
	if username != "" || password != "" {
		options = append(options, ggcrremote.WithAuth(&authn.Basic{
			Username: username,
			Password: password,
		}))
	}

	return options
}

// registryTransport is the round tripper used by the go-containerregistry
// clients, which limits the redirects of a request, makes sure digests come
// from the content received, and limits the size of the manifests, indexes and
// lists of tags and referrers received, as those clients keep them in memory.
type registryTransport struct {
	next       http.RoundTripper
	rateLimits *RateLimitTracker

	// maxResponseSize is the maximum size allowed for the response to any
	// request. When it is not set, only the responses to the requests for
	// manifests, indexes and lists of tags and referrers are limited (to
	// maxManifestSize), as the rest can be layers of any size.
	maxResponseSize int64
}

// newRegistryTransport creates a new registryTransport instance that sends the
// requests using the default transport of the registry client, so that any
// restrictions applied to it are enforced. Both the tracker of rate limits and
// the maximum size of the responses are optional.
func newRegistryTransport(rateLimits *RateLimitTracker, maxResponseSize int64) *registryTransport {
	return &registryTransport{
		next:            ggcrremote.DefaultTransport,
		rateLimits:      rateLimits,
		maxResponseSize: maxResponseSize,
	}
}

// RoundTrip implements the http.RoundTripper interface.
func (t *registryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	redirects := 0
	for r := req.Response; r != nil && r.Request != nil; r = r.Request.Response {
		redirects++
		if redirects > maxRedirects {
			return nil, errors.New("too many redirects")
		}
	}
	resp, err := t.next.RoundTrip(req)
	if err != nil {
		return nil, err
	}

	// go-containerregistry takes the digest of signed schema 1 manifests from
	// this header, even when requesting them by digest, which would allow a
	// registry to pass any content as the manifest requested
	if req.Method == http.MethodGet &&
		resp.Header.Get("Content-Type") == string(ggcrtypes.DockerManifestSchema1Signed) {
		resp.Header.Del(contentDigestHeader)
	}

	if t.rateLimits != nil {
		t.rateLimits.observe(req, resp)
	}

	switch {
	case t.maxResponseSize > 0:
		resp.Body = limits.NewReadCloser(resp.Body, t.maxResponseSize)
	case metadataPathRE.MatchString(originRequest(req).URL.Path):
		resp.Body = limits.NewReadCloser(resp.Body, maxManifestSize)
	}
	return resp, nil
}

// originRequest returns the request that started the chain of redirects the
// request provided belongs to, which is the request itself when it was not
// redirected.
func originRequest(req *http.Request) *http.Request {
	origin := req
	for origin.Response != nil && origin.Response.Request != nil {
		origin = origin.Response.Request
	}
	return origin
}

// layerFinder looks for a layer with a given media type in the manifests of an
// OCI artifact. The registry decides how many manifests and indexes there are
// and how they reference each other, so the finder limits how much of them it
// reads and keeps in memory.
type layerFinder struct {
	repo      registryRepository
	mediaType string
	maxSize   int64

	fetched int
	visited map[string]struct{}
}

// find walks the manifest or index provided, which is located at the given
// depth, until it finds the layer requested. The layer is not fetched when it
// is larger than the maximum size allowed.
func (f *layerFinder) find(
	ctx context.Context,
	desc ocispec.Descriptor,
	data []byte,
	depth int,
) (ocispec.Descriptor, []byte, error) {
	// Traverse index children before concluding the layer is missing
	index, isIndex, err := indexFromDescriptor(desc, data)
	if err != nil {
		return ocispec.Descriptor{}, nil, err
	}
	if isIndex {
		if depth >= maxIndexDepth {
			return ocispec.Descriptor{}, nil, fmt.Errorf("%w: too many nested indexes", ErrArtifactTooComplex)
		}
		for _, child := range index.Manifests {
			if !f.visit(child) {
				continue
			}
			if f.fetched >= maxManifestsFetched {
				return ocispec.Descriptor{}, nil, fmt.Errorf("%w: too many manifests", ErrArtifactTooComplex)
			}
			f.fetched++
			childData, err := fetchDescriptorData(ctx, f.repo, child, "manifest", maxManifestSize)
			if err != nil {
				return ocispec.Descriptor{}, nil, err
			}
			layerDesc, layerData, err := f.find(ctx, child, childData, depth+1)
			if err == nil {
				return layerDesc, layerData, nil
			}
			if !errors.Is(err, ErrLayerNotFound) {
				return ocispec.Descriptor{}, nil, err
			}
		}
		return ocispec.Descriptor{}, nil, ErrLayerNotFound
	}

	// Return the requested layer from a manifest node when available
	manifest, err := unmarshalManifest(data)
	if err != nil {
		return ocispec.Descriptor{}, nil, err
	}
	for _, layer := range manifest.Layers {
		if layer.MediaType == f.mediaType {
			layerData, err := fetchDescriptorData(ctx, f.repo, layer, "layer", f.maxSize)
			if err != nil {
				return ocispec.Descriptor{}, nil, err
			}
			return layer, layerData, nil
		}
	}
	return ocispec.Descriptor{}, nil, ErrLayerNotFound
}

// visit records the manifest or index described as visited, returning false
// if it had been visited already. This prevents cycles and reading the same
// content more than once.
func (f *layerFinder) visit(desc ocispec.Descriptor) bool {
	if desc.Digest == "" {
		return true
	}
	if _, ok := f.visited[desc.Digest.String()]; ok {
		return false
	}
	f.visited[desc.Digest.String()] = struct{}{}
	return true
}

// checkDescriptorSize checks that the size declared by the descriptor provided,
// which describes content of the kind given (e.g. manifest), is not larger than
// the maximum provided.
func checkDescriptorSize(desc ocispec.Descriptor, kind string, maxSize int64) error {
	if desc.Size > maxSize {
		return fmt.Errorf("error reading %s: %w", kind, limits.ContentTooLargeError(maxSize))
	}
	return nil
}

// fetchDescriptorData fetches and reads the content addressed by the provided
// descriptor, which is not requested when the size it declares is larger than
// the maximum provided.
func fetchDescriptorData(
	ctx context.Context,
	repo registryRepository,
	desc ocispec.Descriptor,
	kind string,
	maxSize int64,
) ([]byte, error) {
	if err := checkDescriptorSize(desc, kind, maxSize); err != nil {
		return nil, err
	}
	reader, err := repo.Fetch(ctx, desc)
	if err != nil {
		return nil, translateRegistryError(err)
	}
	defer reader.Close()

	return readDescriptorData(reader, kind, maxSize)
}

// readDescriptorData reads content of the kind given (e.g. manifest) from the
// reader provided. The registry may send more content than declared in its
// descriptor, so the maximum size provided is enforced while reading it.
func readDescriptorData(r io.Reader, kind string, maxSize int64) ([]byte, error) {
	data, err := limits.ReadAll(r, maxSize)
	if err != nil {
		return nil, fmt.Errorf("error reading %s: %w", kind, err)
	}
	return data, nil
}

// descriptors is a list of descriptors with no more than maxManifestEntries
// entries. The limit is enforced while decoding the list, as a document full
// of tiny entries would take many times its size in memory once decoded.
type descriptors []ocispec.Descriptor

// UnmarshalJSON implements the json.Unmarshaler interface.
func (d *descriptors) UnmarshalJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	token, err := dec.Token()
	if err != nil {
		return err
	}
	if token == nil {
		*d = nil
		return nil
	}
	if delim, ok := token.(json.Delim); !ok || delim != '[' {
		return errors.New("invalid list of descriptors")
	}
	list := descriptors{}
	for dec.More() {
		if len(list) == maxManifestEntries {
			return fmt.Errorf("%w: too many entries in a manifest or index", ErrArtifactTooComplex)
		}
		var desc ocispec.Descriptor
		if err := dec.Decode(&desc); err != nil {
			return err
		}
		list = append(list, desc)
	}
	*d = list
	return nil
}

// imageIndex contains the fields of an OCI index or Docker manifest list used
// to look for a layer.
type imageIndex struct {
	MediaType string      `json:"mediaType"`
	Manifests descriptors `json:"manifests"`
}

// imageManifest contains the fields of an OCI manifest used to look for a
// layer.
type imageManifest struct {
	Layers descriptors `json:"layers"`
}

// indexFromDescriptor returns the parsed OCI index when the payload should be
// treated as an OCI index or Docker manifest list.
func indexFromDescriptor(
	desc ocispec.Descriptor,
	data []byte,
) (*imageIndex, bool, error) {
	isExplicitIndex := desc.MediaType == string(ggcrtypes.OCIImageIndex) ||
		desc.MediaType == string(ggcrtypes.DockerManifestList)

	var index imageIndex
	if err := json.Unmarshal(data, &index); err != nil {
		if isExplicitIndex || errors.Is(err, ErrArtifactTooComplex) {
			return nil, false, err
		}
		return nil, false, nil
	}

	if isExplicitIndex ||
		index.MediaType == string(ggcrtypes.OCIImageIndex) ||
		index.MediaType == string(ggcrtypes.DockerManifestList) ||
		len(index.Manifests) > 0 {
		return &index, true, nil
	}
	return nil, false, nil
}

// newRegistryRepository creates an authenticated ORAS repository client for
// the provided OCI reference.
func newRegistryRepository(
	cfg *viper.Viper,
	ref name.Reference,
	username string,
	password string,
) (registryRepository, error) {
	repo, err := orasremote.NewRepository(ref.Context().Name())
	if err != nil {
		return nil, err
	}

	// Prepare an authenticated client with the expected user agent
	client := &orasauth.Client{}
	client.SetUserAgent(httpw.UserAgent)
	username, password = prepareRegistryCredentials(cfg, ref, username, password)
	if username != "" || password != "" {
		client.Credential = orasauth.StaticCredential(repo.Reference.Host(), orasauth.Credential{
			Password: password,
			Username: username,
		})
	}

	repo.Client = client
	return repo, nil
}

// prepareRegistryCredentials returns the explicit credentials provided or the
// configured Docker Hub fallback when applicable.
func prepareRegistryCredentials(
	cfg *viper.Viper,
	ref name.Reference,
	username string,
	password string,
) (string, string) {
	if username != "" || password != "" {
		return username, password
	}
	if cfg != nil && RegistryIsDockerHub(ref) {
		return cfg.GetString("creds.dockerUsername"), cfg.GetString("creds.dockerPassword")
	}
	return "", ""
}

// translateRegistryError maps remote registry errors to the OCI package error
// values used by callers.
func translateRegistryError(err error) error {
	if errors.Is(err, oraserdef.ErrNotFound) {
		return fmt.Errorf("%w: %w", ErrArtifactNotFound, err)
	}
	return err
}

// unmarshalManifest decodes a JSON OCI manifest document.
func unmarshalManifest(data []byte) (*imageManifest, error) {
	var manifest imageManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return nil, err
	}
	return &manifest, nil
}

// RegistryIsDockerHub checks if the registry of the reference provided is the
// Docker Hub.
func RegistryIsDockerHub(ref name.Reference) bool {
	return dockerHubRE.MatchString(ref.Context().Registry.Name())
}
