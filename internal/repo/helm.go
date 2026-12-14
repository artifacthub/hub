package repo

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"slices"
	"time"

	"github.com/artifacthub/hub/internal/httpw"
	"github.com/artifacthub/hub/internal/hub"
	"github.com/artifacthub/hub/internal/limits"
	"github.com/artifacthub/hub/internal/util"
	"github.com/rs/zerolog/log"
	"github.com/spf13/viper"
	helmrepo "helm.sh/helm/v3/pkg/repo"
	"sigs.k8s.io/yaml"
)

const (
	// DefaultMaxHelmIndexSize is the maximum size allowed for the index file
	// of a Helm repository when no other value has been configured.
	DefaultMaxHelmIndexSize = 50 << 20

	// MaxHelmIndexSizeKey is the configuration key of the maximum size allowed
	// for the index file of a Helm repository.
	MaxHelmIndexSizeKey = "limits.helmIndexSize"

	helmIndexTimeout  = 10 * time.Second
	helmRepoIndexFile = "index.yaml"
)

// HelmIndexLoader provides a mechanism to load a Helm repository index file,
// verifying it is valid.
type HelmIndexLoader struct {
	maxSize int64
}

// NewHelmIndexLoader creates a new HelmIndexLoader instance, which does not
// load index files larger than the limit set in the configuration provided.
func NewHelmIndexLoader(cfg *viper.Viper) *HelmIndexLoader {
	return &HelmIndexLoader{
		maxSize: limits.Get(cfg, MaxHelmIndexSizeKey, DefaultMaxHelmIndexSize),
	}
}

// LoadIndex downloads and parses the index file of the provided repository.
func (l *HelmIndexLoader) LoadIndex(r *hub.Repository) (*helmrepo.IndexFile, string, error) {
	maxSize := limits.OrDefault(l.maxSize, DefaultMaxHelmIndexSize)
	indexBytes, err := downloadIndexFile(r, maxSize)
	if err != nil {
		return nil, "", err
	}
	if limits.Near(len(indexBytes), maxSize) {
		log.Warn().
			Str("url", r.URL).
			Int("size", len(indexBytes)).
			Int64("limit", maxSize).
			Msg("helm index file size is over half of the limit")
	}
	indexFile, err := loadIndexFile(indexBytes)
	if err != nil {
		return nil, "", err
	}
	return indexFile, getDigest(indexBytes), nil
}

// newHelmTransport returns the transport used to download index files. It is
// based on the default transport so that any restrictions applied to it are
// also enforced here. Compression is disabled, like the Helm client does, so
// the index file is received as it is served.
func newHelmTransport() (*http.Transport, error) {
	defaultTransport, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, fmt.Errorf("unsupported default transport type: %T", http.DefaultTransport)
	}
	transport := defaultTransport.Clone()
	transport.DisableCompression = true
	return transport, nil
}

// downloadIndexFile downloads the index file of the Helm repository provided,
// which cannot be larger than the maximum size provided. The Helm client is
// not used because it reads the whole file regardless of its size.
func downloadIndexFile(r *hub.Repository, maxSize int64) ([]byte, error) {
	// Prepare index file url
	parsedURL, err := url.Parse(r.URL)
	if err != nil {
		return nil, err
	}
	parsedURL.RawPath = path.Join(parsedURL.RawPath, helmRepoIndexFile)
	parsedURL.Path = path.Join(parsedURL.Path, helmRepoIndexFile)
	indexURL := parsedURL.String()

	// Fetch index file content from remote location
	transport, err := newHelmTransport()
	if err != nil {
		return nil, err
	}
	defer transport.CloseIdleConnections()
	hc := &http.Client{
		CheckRedirect: util.CheckRedirect,
		Timeout:       helmIndexTimeout,
		Transport:     transport,
	}
	req, err := httpw.NewRequest(http.MethodGet, indexURL, nil)
	if err != nil {
		return nil, err
	}
	if r.AuthUser != "" && r.AuthPass != "" {
		req.SetBasicAuth(r.AuthUser, r.AuthPass)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("failed to fetch %s : %s", indexURL, resp.Status)
	}
	data, err := limits.ReadBody(resp, maxSize)
	if err != nil {
		return nil, fmt.Errorf("error reading index file: %w", err)
	}
	return data, nil
}

// loadIndexFile reads and parses a Helm repository's index file.
func loadIndexFile(indexBytes []byte) (*helmrepo.IndexFile, error) {
	indexFile := &helmrepo.IndexFile{}
	if err := yaml.UnmarshalStrict(indexBytes, indexFile); err != nil {
		return nil, err
	}
	if indexFile.APIVersion == "" {
		return nil, helmrepo.ErrNoAPIVersion
	}
	// Remove nil and metadata-less entries before sorting, since SortEntries
	// dereferences each entry's metadata.
	for name, entries := range indexFile.Entries {
		filtered := slices.DeleteFunc(entries, func(cv *helmrepo.ChartVersion) bool {
			return cv == nil || cv.Metadata == nil
		})
		if skipped := len(entries) - len(filtered); skipped > 0 {
			log.Warn().Str("chart", name).Int("skipped", skipped).Msg("skipped invalid entries in helm index file")
		}
		if len(filtered) == 0 {
			delete(indexFile.Entries, name)
		} else {
			indexFile.Entries[name] = filtered
		}
	}
	indexFile.SortEntries()
	return indexFile, nil
}

// getDigest returns the digest of a Helm repository's index file.
func getDigest(indexBytes []byte) string {
	indexFile := &helmrepo.IndexFile{}
	_ = yaml.UnmarshalStrict(indexBytes, indexFile)
	indexFile.Generated = time.Time{}
	indexBytes, _ = yaml.Marshal(indexFile)
	hash := sha256.Sum256(indexBytes)
	digest := hex.EncodeToString(hash[:])
	return digest
}
