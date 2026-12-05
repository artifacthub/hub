package hub

import (
	"context"
	"os"

	"github.com/artifacthub/hub/internal/img"
	"github.com/rs/zerolog"
	"github.com/spf13/viper"
)

const (
	// HasNotChanged is a snapshot digest value that indicates that the digest
	// has not changed.
	HasNotChanged = "has-not-changed"
)

// TrackerServices represents a set of services that must be provided to a
// Tracker instance so that it can perform its tasks.
type TrackerServices struct {
	Ctx                context.Context
	Cfg                *viper.Viper
	Rm                 RepositoryManager
	Pm                 PackageManager
	Rc                 RepositoryCloner
	Ec                 ErrorsCollector
	Hc                 HTTPClient
	Op                 OCIPuller
	Is                 img.Store
	Sc                 OCISignatureChecker
	Pcc                PackageCategoryClassifier
	SetupTrackerSource TrackerSourceLoader
}

// TrackerSource defines the methods a TrackerSource implementation must
// provide.
type TrackerSource interface {
	// GetPackagesAvailable represents a function that returns a list of
	// available packages in a given repository. Each repository kind will
	// require using a specific TrackerSource implementation that will know
	// best how to get the available packages in the repository. The key used
	// in the returned map is expected to be built using the BuildKey helper
	// function in the pkg package.
	GetPackagesAvailable() (map[string]*Package, error)
}

// TrackerSourceInput represents the input provided to a TrackerSource to get
// the packages available in a repository when tracking it. Sources should skip
// the package versions ignored by the repository metadata provided, and must
// treat that metadata as read-only.
type TrackerSourceInput struct {
	Repository         *Repository
	RepositoryDigest   string
	RepositoryMetadata *RepositoryMetadata
	PackagesRegistered map[string]string

	// Root is the root of the local copy of the repository, when the repository
	// kind requires cloning it. All files must be read through it, so that
	// nothing outside of the repository can be accessed.
	Root *os.Root

	// BasePath is the path where the packages are located, relative to Root.
	BasePath string

	Svc *TrackerSourceServices
}

// TrackerSourceLoader represents a function that sets up the appropriate
// tracker source for a given repository.
type TrackerSourceLoader func(i *TrackerSourceInput) TrackerSource

// TrackerSourceServices represents a set of services that will be provided to
// a TrackerSource instance so that it can perform its tasks.
type TrackerSourceServices struct {
	Ctx    context.Context
	Cfg    *viper.Viper
	Ec     ErrorsCollector
	Hc     HTTPClient
	Op     OCIPuller
	Is     img.Store
	Sc     OCISignatureChecker
	Logger zerolog.Logger
}
