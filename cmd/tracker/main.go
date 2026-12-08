package main

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"runtime/debug"
	"sync"
	"syscall"
	"time"

	"github.com/artifacthub/hub/internal/authz"
	"github.com/artifacthub/hub/internal/category"
	"github.com/artifacthub/hub/internal/hub"
	"github.com/artifacthub/hub/internal/oci"
	"github.com/artifacthub/hub/internal/pkg"
	"github.com/artifacthub/hub/internal/repo"
	"github.com/artifacthub/hub/internal/tracker"
	"github.com/artifacthub/hub/internal/util"
	"github.com/rs/zerolog/log"
	"github.com/spf13/viper"
)

var (
	errTimeout = errors.New("repository tracking timed out")
)

func main() {
	// Setup configuration and logger
	cfg, err := util.SetupConfig("tracker")
	if err != nil {
		log.Fatal().Err(err).Msg("configuration setup failed")
	}
	setCfgDefaults(cfg)
	fields := map[string]interface{}{"cmd": "tracker"}
	if err := util.SetupLogger(cfg, fields); err != nil {
		log.Fatal().Err(err).Msg("logger setup failed")
	}

	// Apply the address restrictions to the default transports, if enabled
	if err := util.SetupDefaultTransports(cfg.GetBool("restrictedHTTPClient")); err != nil {
		log.Fatal().Err(err).Msg("default transports setup failed")
	}

	// Shutdown gracefully when SIGINT or SIGTERM signal is received
	log.Info().Int("pid", os.Getpid()).Msg("tracker started")
	ctx, cancel := context.WithCancel(context.Background())
	shutdown := make(chan os.Signal, 1)
	signal.Notify(shutdown, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-shutdown
		cancel()
		log.Info().Msg("tracker shutting down..")
	}()

	// Setup services
	db, err := util.SetupDB(cfg)
	if err != nil {
		log.Fatal().Err(err).Msg("database setup failed")
	}
	az, err := authz.NewAuthorizer(db)
	if err != nil {
		log.Fatal().Err(err).Msg("authorizer setup failed")
	}
	hc := util.SetupHTTPClient(cfg.GetBool("restrictedHTTPClient"), util.HTTPClientDefaultTimeout)
	rm := repo.NewManager(cfg, db, az, hc)
	pm := pkg.NewManager(db)
	is, err := util.SetupImageStore(cfg, db, hc)
	if err != nil {
		log.Fatal().Err(err).Msg("image store setup failed")
	}
	ec := repo.NewErrorsCollector(rm, repo.Tracker)
	op := oci.NewPuller(cfg)
	pcc, err := category.NewEmbeddedClassifier()
	if err != nil {
		log.Fatal().Err(err).Msg("package category classifier setup failed")
	}
	svc := &hub.TrackerServices{
		Ctx:                ctx,
		Cfg:                cfg,
		Rm:                 rm,
		Pm:                 pm,
		Rc:                 repo.NewCloner(cfg),
		Ec:                 ec,
		Hc:                 hc,
		Op:                 op,
		Is:                 is,
		Sc:                 oci.NewSignatureChecker(cfg),
		Pcc:                pcc,
		SetupTrackerSource: tracker.SetupSource,
	}

	// Predict again the category of the packages whose category was predicted
	// on full runs, so that a new embedded model is applied to all of them
	if len(cfg.GetStringSlice("tracker.repositoriesNames")) == 0 &&
		len(cfg.GetStringSlice("tracker.repositoriesKinds")) == 0 {
		if err := category.Repredict(ctx, category.NewManager(db), pcc); err != nil {
			log.Error().Err(err).Msg("error predicting packages categories again")
		}
	}

	// Track registered repositories
	repos, err := tracker.GetRepositories(ctx, cfg, rm)
	if err != nil {
		log.Fatal().Err(err).Msg("error getting repositories")
	}
	limiter := make(chan struct{}, cfg.GetInt("tracker.concurrency"))
	var wg sync.WaitGroup
L:
	for _, r := range repos {
		select {
		case <-ctx.Done():
			break L
		default:
		}

		limiter <- struct{}{}
		wg.Add(1)
		go func(r *hub.Repository) {
			defer func() {
				<-limiter
				wg.Done()
			}()
			logger := log.With().Str("repo", r.Name).Str("kind", hub.GetKindName(r.Kind)).Logger()
			done := make(chan struct{})
			go func() {
				defer func() {
					done <- struct{}{}
				}()
				defer func() {
					if r := recover(); r != nil {
						logger.Error().Bytes("stacktrace", debug.Stack()).Interface("recover", r).Send()
					}
				}()
				t := tracker.New(svc, r, logger)
				if err := t.Run(); err != nil {
					logger.Error().Err(err).Send()
					svc.Ec.Append(r.RepositoryID, err.Error())
				}
			}()
			select {
			case <-done:
			case <-time.After(cfg.GetDuration("tracker.repositoryTimeout")):
				logger.Error().Err(errTimeout).Send()
				svc.Ec.Append(r.RepositoryID, errTimeout.Error())
			}
		}(r)
	}
	wg.Wait()
	ec.Flush()
	log.Info().Msg("tracker finished")
}

// setCfgDefaults sets the default values for some configuration options.
func setCfgDefaults(cfg *viper.Viper) {
	cfg.SetDefault("tracker.concurrency", 1)
	cfg.SetDefault("tracker.repositoryTimeout", 15*time.Minute)
}
