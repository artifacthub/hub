package helmplugin

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"regexp"

	"github.com/Masterminds/semver/v3"
	"github.com/artifacthub/hub/internal/hub"
	"github.com/artifacthub/hub/internal/license"
	"github.com/artifacthub/hub/internal/pkg"
	"github.com/artifacthub/hub/internal/util"
	"github.com/hashicorp/go-multierror"
	"helm.sh/helm/v3/pkg/plugin"
	"sigs.k8s.io/yaml"
)

var (
	// licenseRE is a regular expression used to locate a license file in the
	// repository.
	licenseRE = regexp.MustCompile(`(?i)license.*`)
)

// TrackerSource is a hub.TrackerSource implementation for Helm plugins
// repositories.
type TrackerSource struct {
	i *hub.TrackerSourceInput
}

// NewTrackerSource creates a new TrackerSource instance.
func NewTrackerSource(i *hub.TrackerSourceInput) *TrackerSource {
	return &TrackerSource{i}
}

// GetPackagesAvailable implements the TrackerSource interface.
func (s *TrackerSource) GetPackagesAvailable() (map[string]*hub.Package, error) {
	packagesAvailable := make(map[string]*hub.Package)

	// Walk the path provided looking for available packages
	fsys, err := fs.Sub(s.i.Root.FS(), s.i.BasePath)
	if err != nil {
		return nil, err
	}
	err = fs.WalkDir(fsys, ".", func(relativePath string, d fs.DirEntry, err error) error {
		// Return ASAP if context is cancelled
		select {
		case <-s.i.Svc.Ctx.Done():
			return s.i.Svc.Ctx.Err()
		default:
		}

		// If an error is raised while visiting a path or the path is not a
		// directory, we skip it
		if err != nil || !d.IsDir() {
			return nil
		}

		// Get plugin metadata
		pkgPath := path.Join(s.i.BasePath, relativePath)
		pluginMetadataPath := path.Join(pkgPath, plugin.PluginFileName)
		md, err := GetMetadata(s.i.Root, pluginMetadataPath)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				s.warn(fmt.Errorf("error getting plugin metadata (path: %s): %w", pluginMetadataPath, err))
			}
			return nil
		}

		// Prepare and store package version
		p, err := PreparePackage(s.i.Repository, md, s.i.Root, pkgPath)
		if err != nil {
			s.warn(fmt.Errorf("error preparing package %s version %s: %w", md.Name, md.Version, err))
			return nil
		}

		// Skip package versions ignored in the repository metadata
		if s.i.RepositoryMetadata.IgnoresPackage(p.Name, p.Version) {
			return nil
		}

		packagesAvailable[pkg.BuildKey(p)] = p

		return nil
	})
	if err != nil {
		return nil, err
	}

	return packagesAvailable, nil
}

// warn is a helper that sends the error provided to the errors collector and
// logs it as a warning.
func (s *TrackerSource) warn(err error) {
	s.i.Svc.Logger.Warn().Err(err).Send()
	s.i.Svc.Ec.Append(s.i.Repository.RepositoryID, err.Error())
}

// GetMetadata reads, parses and validates the plugin metadata file, located in
// the given root (mdFile must be relative to it). When the metadata file is
// parsed successfully but it is not valid, the parsed metadata is returned
// along with the validation error.
func GetMetadata(root *os.Root, mdFile string) (*plugin.Metadata, error) {
	data, err := util.ReadFile(root, mdFile)
	if err != nil {
		return nil, fmt.Errorf("error reading plugin metadata file: %w", err)
	}
	var md *plugin.Metadata
	if err = yaml.Unmarshal(data, &md); err != nil {
		return nil, fmt.Errorf("error unmarshaling plugin metadata file: %w", err)
	}
	if md == nil {
		return nil, errors.New("error unmarshaling plugin metadata file: empty content")
	}
	if err := validateMetadata(md); err != nil {
		return md, fmt.Errorf("error validating plugin metadata: %w", err)
	}
	return md, nil
}

// validateMetadata checks if the plugin metadata provided is valid.
func validateMetadata(md *plugin.Metadata) error {
	var errs *multierror.Error

	if err := pkg.ValidateName(md.Name); err != nil {
		errs = multierror.Append(errs, err)
	}
	if md.Version == "" {
		errs = multierror.Append(errs, errors.New("version not provided"))
	} else if _, err := semver.NewVersion(md.Version); err != nil {
		errs = multierror.Append(errs, fmt.Errorf("invalid version (semver expected): %w", err))
	}
	if md.Description == "" {
		errs = multierror.Append(errs, errors.New("description not provided"))
	}

	return errs.ErrorOrNil()
}

// PreparePackage prepares a package version using the plugin metadata and the
// files in the path provided, which must be relative to the given root.
func PreparePackage(
	r *hub.Repository,
	md *plugin.Metadata,
	root *os.Root,
	pkgPath string,
) (*hub.Package, error) {
	// Parse version (previously validated)
	sv, _ := semver.NewVersion(md.Version)
	version := sv.String()

	// Prepare package from metadata
	p := &hub.Package{
		Name:        md.Name,
		Version:     version,
		Description: md.Description,
		Keywords: []string{
			"helm",
			"helm-plugin",
		},
		Links: []*hub.Link{
			{
				Name: "Source",
				URL:  r.URL,
			},
		},
		Repository: r,
	}

	// Include readme file if available
	readme, err := util.ReadFile(root, path.Join(pkgPath, "README.md"))
	if err == nil {
		p.Readme = string(readme)
	}

	// Process and include license if available
	files, err := fs.ReadDir(root.FS(), pkgPath)
	if err == nil {
		for _, file := range files {
			if licenseRE.Match([]byte(file.Name())) {
				licenseFile, err := util.ReadFile(root, path.Join(pkgPath, file.Name()))
				if err == nil {
					p.License = license.Detect(licenseFile)
					break
				}
			}
		}
	}

	return p, nil
}
