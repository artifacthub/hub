package tracker

import (
	"errors"
	"fmt"
	"os"
	"path"

	"github.com/artifacthub/hub/internal/hub"
	"github.com/artifacthub/hub/internal/pkg"
	"github.com/artifacthub/hub/internal/repo"
	"github.com/rs/zerolog"
)

// Tracker is in charge of tracking the packages available in the repository
// provided, registering and unregistering them as needed.
type Tracker struct {
	svc    *hub.TrackerServices
	r      *hub.Repository
	logger zerolog.Logger
}

// New creates a new Tracker instance.
func New(svc *hub.TrackerServices, r *hub.Repository, logger zerolog.Logger) *Tracker {
	return &Tracker{
		svc:    svc,
		r:      r,
		logger: logger,
	}
}

// Run initializes the tracking of the repository provided.
func (t *Tracker) Run() error {
	// OLM repositories using an oci url may still be stored in the database.
	// They cannot be processed, but their packages are not unregistered.
	if repo.IsOLMOCI(t.r) {
		return repo.ErrOLMOCINotSupported
	}

	// Check if repository has been updated since last time it was processed
	remoteDigest, err := t.svc.Rm.GetRemoteDigest(t.svc.Ctx, t.r)
	if err != nil {
		return fmt.Errorf("error getting repository remote digest: %w", err)
	}
	bypassDigestCheck := t.svc.Cfg.GetBool("tracker.bypassDigestCheck")
	if remoteDigest != "" && t.r.Digest == remoteDigest && !bypassDigestCheck {
		return nil
	}

	// Initialize logs for this repository in the errors collector
	t.logger.Debug().Msg("tracking repository")
	t.svc.Ec.Init(t.r.RepositoryID)

	// Clone repository when applicable and get its metadata. The files in the
	// local copy are always accessed through its root, using paths relative
	// to it, so that nothing outside of the repository can be read.
	tmpDir, packagesPath, err := t.cloneRepository()
	if err != nil {
		cloneErr := fmt.Errorf("error cloning repository: %w", err)
		if errors.Is(err, repo.ErrGitRepositoryTooLarge) {
			t.saveRejection(remoteDigest, cloneErr)
		}
		return cloneErr
	}
	var root *os.Root
	var basePath string
	if tmpDir != "" {
		defer os.RemoveAll(tmpDir)
		root, err = os.OpenRoot(tmpDir)
		if err != nil {
			return fmt.Errorf("error opening repository root: %w", err)
		}
		defer root.Close()
		basePath = path.Clean(packagesPath)
	}
	md, err := t.svc.Rm.GetMetadata(t.r, root, basePath)
	if err != nil && !errors.Is(err, repo.ErrMetadataNotFound) {
		t.warn(fmt.Errorf("error getting repository metadata: %w", err))
	}

	// Load packages already registered from this repository
	packagesRegistered, err := t.svc.Rm.GetPackagesDigest(t.svc.Ctx, t.r.RepositoryID)
	if err != nil {
		return fmt.Errorf("error getting packages registered: %w", err)
	}

	// Get packages available in repository
	i := &hub.TrackerSourceInput{
		Repository:         t.r,
		RepositoryDigest:   remoteDigest,
		RepositoryMetadata: md,
		PackagesRegistered: packagesRegistered,
		Root:               root,
		BasePath:           basePath,
		Svc: &hub.TrackerSourceServices{
			Ctx:    t.svc.Ctx,
			Cfg:    t.svc.Cfg,
			Ec:     t.svc.Ec,
			Hc:     t.svc.Hc,
			Op:     t.svc.Op,
			Is:     t.svc.Is,
			Sc:     t.svc.Sc,
			Logger: t.logger,
		},
	}
	source := t.svc.SetupTrackerSource(i)
	packagesAvailable, err := source.GetPackagesAvailable()
	if err != nil {
		return fmt.Errorf("error getting packages available: %w", err)
	}

	// Register available packages when needed
	for _, p := range packagesAvailable {
		// Return ASAP if context is cancelled
		select {
		case <-t.svc.Ctx.Done():
			return t.svc.Ctx.Err()
		default:
		}

		// Check if this package version is already registered
		digest, ok := packagesRegistered[pkg.BuildKey(p)]
		if ok && (p.Digest == digest || p.Digest == hub.HasNotChanged) && !bypassDigestCheck {
			continue
		}

		// Check if this package should be ignored (safety net, sources are
		// expected to have filtered ignored packages already)
		if md.IgnoresPackage(p.Name, p.Version) {
			continue
		}

		// Set package category source, predicting the category if needed.
		// Packages whose prediction is below the confidence threshold (unknown
		// category) are still marked as predicted, so that they remain eligible
		// for future predictions.
		switch {
		case p.Category > 0:
			p.CategorySource = hub.PackageCategorySourcePublisher
		case p.Category == hub.SkipCategoryPrediction:
			p.Category, p.CategorySource = hub.UnknownCategory, hub.PackageCategorySourceSkip
		default:
			p.Category, p.CategorySource = t.svc.Pcc.Predict(p), hub.PackageCategorySourcePredicted
		}

		// Register package
		t.logger.Debug().Str("name", p.Name).Str("v", p.Version).Msg("registering package")
		if err := t.svc.Pm.Register(t.svc.Ctx, p); err != nil {
			t.warn(fmt.Errorf("error registering package %s version %s: %w", p.Name, p.Version, err))
		}
	}

	// Unregister packages not available anymore or ignored. An empty list of
	// packages available is not trusted to unregister packages (it may be the
	// result of a transient issue), but ignored packages are always unregistered
	// as this is an explicit request from the repository owner.
	if !t.r.PackagesDeletionProtection {
		for key := range packagesRegistered {
			// Return ASAP if context is cancelled
			select {
			case <-t.svc.Ctx.Done():
				return t.svc.Ctx.Err()
			default:
			}

			// Unregister pkg if it's not available anymore or if it's ignored
			name, version := pkg.ParseKey(key)
			_, available := packagesAvailable[key]
			ignored := md.IgnoresPackage(name, version)
			if (len(packagesAvailable) > 0 && !available) || ignored {
				t.logger.Debug().Str("name", name).Str("v", version).Msg("unregistering package")
				p := &hub.Package{
					Name:       name,
					Version:    version,
					Repository: t.r,
				}
				if err := t.svc.Pm.Unregister(t.svc.Ctx, p); err != nil {
					t.warn(fmt.Errorf("error unregistering package %s version %s: %w", name, version, err))
				}
			}
		}
	}

	// Set verified publisher flag if needed
	if err := setVerifiedPublisherFlag(t.svc.Ctx, t.svc.Rm, t.r, md); err != nil {
		t.warn(fmt.Errorf("error setting verified publisher flag: %w", err))
	}

	// Update repository digest if needed
	t.updateDigest(remoteDigest)

	return nil
}

// saveRejection persists the rejection error and updates the repository digest
// so an over-limit git repository is not downloaded again until a new commit is
// pushed (Tekton repos using git-based versioning have an empty digest and are
// not skipped). The tracking error is saved before the digest so an early exit
// or failed write cannot leave the digest saved without the error; the later
// flush by the errors collector writes the exact same error string, which is
// idempotent in set_last_tracking_results.
func (t *Tracker) saveRejection(remoteDigest string, cloneErr error) {
	if remoteDigest == "" || remoteDigest == t.r.Digest {
		return
	}
	if err := t.svc.Rm.SetLastTrackingResults(t.svc.Ctx, t.r.RepositoryID, cloneErr.Error()); err != nil {
		t.logger.Warn().Err(fmt.Errorf("error setting last tracking results: %w", err)).Send()
		return
	}
	t.updateDigest(remoteDigest)
}

// updateDigest updates the repository digest in the database when a new
// non-empty digest was obtained.
func (t *Tracker) updateDigest(remoteDigest string) {
	if remoteDigest != "" && remoteDigest != t.r.Digest {
		if err := t.svc.Rm.UpdateDigest(t.svc.Ctx, t.r.RepositoryID, remoteDigest); err != nil {
			t.logger.Warn().Err(fmt.Errorf("error updating repository digest: %w", err)).Send()
		}
	}
}

// cloneRepository creates a local copy of the repository provided to the
// tracker instance when applicable to the repository kind.
func (t *Tracker) cloneRepository() (string, string, error) {
	var tmpDir, packagesPath string
	var err error

	switch t.r.Kind {
	case
		hub.Container,
		hub.Helm,
		hub.Kagent:
		// These repositories are not cloned
	case
		hub.ArgoTemplate,
		hub.Backstage,
		hub.Bootc,
		hub.CoreDNS,
		hub.Falco,
		hub.Gatekeeper,
		hub.Headlamp,
		hub.HelmPlugin,
		hub.InspektorGadget,
		hub.KCL,
		hub.KedaScaler,
		hub.Keptn,
		hub.KnativeClientPlugin,
		hub.Krew,
		hub.KubeArmor,
		hub.Kubewarden,
		hub.Kyverno,
		hub.Meshery,
		hub.OLM,
		hub.OPA,
		hub.OpenCost,
		hub.Radius,
		hub.TBAction,
		hub.TektonPipeline,
		hub.TektonTask,
		hub.TektonStepAction:
		tmpDir, packagesPath, err = t.svc.Rc.CloneRepository(t.svc.Ctx, t.r)
	}

	return tmpDir, packagesPath, err
}

// warn is a helper that sends the error provided to the errors collector and
// logs it as a warning.
func (t *Tracker) warn(err error) {
	t.logger.Warn().Err(err).Send()
	t.svc.Ec.Append(t.r.RepositoryID, err.Error())
}
