package tracker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/artifacthub/hub/internal/category"
	"github.com/artifacthub/hub/internal/hub"
	"github.com/artifacthub/hub/internal/img"
	"github.com/artifacthub/hub/internal/pkg"
	"github.com/artifacthub/hub/internal/repo"
	"github.com/artifacthub/hub/internal/tests"
	"github.com/artifacthub/hub/internal/tracker/source"
	"github.com/rs/zerolog"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestTracker(t *testing.T) {
	// Define some repositories and packages for the tests
	r1 := &hub.Repository{
		RepositoryID: "repo1",
		Kind:         hub.Helm,
		URL:          "https://repo.url",
	}
	p1v1 := &hub.Package{
		Name:       "pkg1",
		Version:    "1.0.0",
		Repository: r1,
	}
	p1v2 := &hub.Package{
		Name:       "pkg1",
		Version:    "2.0.0",
		Repository: r1,
	}
	p2v1 := &hub.Package{
		Name:       "pkg2",
		Version:    "1.0.0",
		Repository: r1,
	}

	t.Run("error getting repository remote digest", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		r := &hub.Repository{}
		sw := newServicesWrapper()
		sw.rm.On("GetRemoteDigest", sw.svc.Ctx, r).Return("", tests.ErrFake)

		// Run test and check expectations
		err := New(sw.svc, r, zerolog.Nop()).Run()
		assert.True(t, errors.Is(err, tests.ErrFake))
		sw.assertExpectations(t)
	})

	t.Run("stored olm repository using an oci url", func(t *testing.T) {
		t.Parallel()

		for _, url := range []string{"oci://registry.io/org1/index:latest", "OCI://registry.io/org1/index:latest"} {
			t.Run(url, func(t *testing.T) {
				t.Parallel()

				// Setup services and expectations (no calls are expected, so
				// no remote digest, clone, or unregistering is attempted)
				r := &hub.Repository{
					RepositoryID: "repo1",
					Kind:         hub.OLM,
					URL:          url,
				}
				sw := newServicesWrapper()

				// Run test and check expectations
				err := New(sw.svc, r, zerolog.Nop()).Run()
				assert.True(t, errors.Is(err, repo.ErrOLMOCINotSupported))
				sw.assertExpectations(t)
				sw.rm.AssertNotCalled(t, "GetRemoteDigest", mock.Anything, mock.Anything)
				sw.rc.AssertNotCalled(t, "CloneRepository", mock.Anything, mock.Anything)
				sw.pm.AssertNotCalled(t, "Unregister", mock.Anything, mock.Anything)
			})
		}
	})

	t.Run("repository has not been updated, same digest", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		r := &hub.Repository{
			Digest: "digest",
		}
		sw := newServicesWrapper()
		sw.rm.On("GetRemoteDigest", sw.svc.Ctx, r).Return(r.Digest, nil)

		// Run test and check expectations
		err := New(sw.svc, r, zerolog.Nop()).Run()
		assert.Nil(t, err)
		sw.assertExpectations(t)
	})

	t.Run("repository has not been updated, but bypassDigestCheck is enabled", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		r := &hub.Repository{
			RepositoryID: "repo1",
			Digest:       "digest",
		}
		sw := newServicesWrapper()
		sw.svc.Cfg.Set("tracker.bypassDigestCheck", true)
		sw.rm.On("GetRemoteDigest", sw.svc.Ctx, r).Return(r.Digest, nil)
		sw.ec.On("Init", r.RepositoryID)
		sw.rm.On("GetMetadata", r, (*os.Root)(nil), "").Return(nil, nil)
		sw.rm.On("GetPackagesDigest", sw.svc.Ctx, r.RepositoryID).Return(nil, tests.ErrFake)

		// Run test and check expectations
		err := New(sw.svc, r, zerolog.Nop()).Run()
		assert.True(t, errors.Is(err, tests.ErrFake))
		sw.assertExpectations(t)
	})

	t.Run("error cloning or exporting repository", func(t *testing.T) {
		repositories := []*hub.Repository{
			{
				RepositoryID: "test1",
				Kind:         hub.OLM,
				URL:          "https://github.com/org1/repo1",
			},
			{
				RepositoryID: "test2",
				Kind:         hub.OPA,
			},
		}
		for _, r := range repositories {
			t.Run(r.RepositoryID, func(t *testing.T) {
				t.Parallel()

				// Setup services and expectations
				sw := newServicesWrapper()
				sw.rm.On("GetRemoteDigest", sw.svc.Ctx, r).Return("digest", nil)
				sw.ec.On("Init", r.RepositoryID)
				sw.rc.On("CloneRepository", sw.svc.Ctx, r).Return("", "", tests.ErrFake)

				// Run test and check expectations
				err := New(sw.svc, r, zerolog.Nop()).Run()
				assert.True(t, errors.Is(err, tests.ErrFake))
				sw.assertExpectations(t)
			})
		}
	})

	t.Run("error cloning repository: git repository too large updates digest", func(t *testing.T) {
		testCases := []struct {
			name                 string
			repoDigest           string
			remoteDigest         string
			bypassDigest         bool
			expectSetResultsCall bool
			setResultsErr        error
			expectUpdateCall     bool
			updateErr            error
		}{
			{
				name:                 "persists tracking error before updating digest",
				remoteDigest:         "new-digest",
				expectSetResultsCall: true,
				expectUpdateCall:     true,
			},
			{
				name:                 "still returns clone error when updating digest fails",
				remoteDigest:         "new-digest",
				expectSetResultsCall: true,
				expectUpdateCall:     true,
				updateErr:            tests.ErrFake,
			},
			{
				name:                 "does not update digest when persisting tracking error fails",
				remoteDigest:         "new-digest",
				expectSetResultsCall: true,
				setResultsErr:        tests.ErrFake,
				expectUpdateCall:     false,
			},
			{
				name:                 "does not update digest when remote digest is empty",
				remoteDigest:         "",
				expectSetResultsCall: false,
				expectUpdateCall:     false,
			},
			{
				name:                 "does not update digest when remote digest matches stored digest",
				repoDigest:           "same-digest",
				remoteDigest:         "same-digest",
				bypassDigest:         true,
				expectSetResultsCall: false,
				expectUpdateCall:     false,
			},
		}
		for _, tc := range testCases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				r := &hub.Repository{
					RepositoryID: "repo1",
					Kind:         hub.OPA,
					URL:          "https://github.com/org1/repo1",
					Digest:       tc.repoDigest,
				}
				cloneErr := fmt.Errorf("%w: object too large", repo.ErrGitRepositoryTooLarge)
				expectedErrMsg := fmt.Sprintf("error cloning repository: %s", cloneErr.Error())
				sw := newServicesWrapper()
				if tc.bypassDigest {
					sw.svc.Cfg.Set("tracker.bypassDigestCheck", true)
				}
				sw.rm.On("GetRemoteDigest", sw.svc.Ctx, r).Return(tc.remoteDigest, nil)
				sw.ec.On("Init", r.RepositoryID)
				sw.rc.On("CloneRepository", sw.svc.Ctx, r).Return("", "", cloneErr)
				var callOrder []string
				if tc.expectSetResultsCall {
					sw.rm.On("SetLastTrackingResults", sw.svc.Ctx, r.RepositoryID, expectedErrMsg).
						Run(func(_ mock.Arguments) { callOrder = append(callOrder, "SetLastTrackingResults") }).
						Return(tc.setResultsErr)
				}
				if tc.expectUpdateCall {
					sw.rm.On("UpdateDigest", sw.svc.Ctx, r.RepositoryID, tc.remoteDigest).
						Run(func(_ mock.Arguments) { callOrder = append(callOrder, "UpdateDigest") }).
						Return(tc.updateErr)
				}

				err := New(sw.svc, r, zerolog.Nop()).Run()
				require.ErrorIs(t, err, repo.ErrGitRepositoryTooLarge)
				if tc.expectSetResultsCall && tc.expectUpdateCall {
					assert.Equal(t, []string{"SetLastTrackingResults", "UpdateDigest"}, callOrder)
				}
				sw.assertExpectations(t)
			})
		}
	})

	t.Run("cloned repository files are accessed through its root", func(t *testing.T) {
		testCases := []struct {
			packagesPath     string
			expectedBasePath string
		}{
			{"", "."},
			{"path/to/packages", "path/to/packages"},
		}
		for _, tc := range testCases {
			t.Run(tc.packagesPath, func(t *testing.T) {
				t.Parallel()

				// Setup services and expectations
				r := &hub.Repository{
					RepositoryID: "repo1",
					Kind:         hub.OPA,
				}
				tmpDir := t.TempDir()
				isRepoRoot := mock.MatchedBy(func(root *os.Root) bool {
					return root != nil && root.Name() == tmpDir
				})
				sw := newServicesWrapper()
				sw.rm.On("GetRemoteDigest", sw.svc.Ctx, r).Return("", nil)
				sw.ec.On("Init", r.RepositoryID)
				sw.rc.On("CloneRepository", sw.svc.Ctx, r).Return(tmpDir, tc.packagesPath, nil)
				sw.rm.On("GetMetadata", r, isRepoRoot, tc.expectedBasePath).Return(nil, nil)
				sw.rm.On("GetPackagesDigest", sw.svc.Ctx, r.RepositoryID).Return(nil, nil)
				sw.src.On("GetPackagesAvailable").Return(nil, nil)
				var input *hub.TrackerSourceInput
				sw.svc.SetupTrackerSource = func(i *hub.TrackerSourceInput) hub.TrackerSource {
					input = i
					return sw.src
				}

				// Run test and check expectations
				err := New(sw.svc, r, zerolog.Nop()).Run()
				assert.Nil(t, err)
				require.NotNil(t, input)
				require.NotNil(t, input.Root)
				assert.Equal(t, tmpDir, input.Root.Name())
				assert.Equal(t, tc.expectedBasePath, input.BasePath)
				assert.NoDirExists(t, tmpDir)
				sw.assertExpectations(t)
			})
		}
	})

	t.Run("error loading packages registered", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := newServicesWrapper()
		sw.rm.On("GetRemoteDigest", sw.svc.Ctx, r1).Return("", nil)
		sw.ec.On("Init", r1.RepositoryID)
		sw.rm.On("GetMetadata", r1, (*os.Root)(nil), "").Return(nil, nil)
		sw.rm.On("GetPackagesDigest", sw.svc.Ctx, r1.RepositoryID).Return(nil, tests.ErrFake)

		// Run test and check expectations
		err := New(sw.svc, r1, zerolog.Nop()).Run()
		assert.True(t, errors.Is(err, tests.ErrFake))
		sw.assertExpectations(t)
	})

	t.Run("error getting packages available", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := newServicesWrapper()
		sw.rm.On("GetRemoteDigest", sw.svc.Ctx, r1).Return("", nil)
		sw.ec.On("Init", r1.RepositoryID)
		sw.rm.On("GetMetadata", r1, (*os.Root)(nil), "").Return(nil, nil)
		sw.rm.On("GetPackagesDigest", sw.svc.Ctx, r1.RepositoryID).Return(nil, nil)
		sw.src.On("GetPackagesAvailable").Return(nil, tests.ErrFake)

		// Run test and check expectations
		err := New(sw.svc, r1, zerolog.Nop()).Run()
		assert.True(t, errors.Is(err, tests.ErrFake))
		sw.assertExpectations(t)
	})

	t.Run("no packages available, nothing to do", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := newServicesWrapper()
		sw.rm.On("GetRemoteDigest", sw.svc.Ctx, r1).Return("", nil)
		sw.ec.On("Init", r1.RepositoryID)
		sw.rm.On("GetMetadata", r1, (*os.Root)(nil), "").Return(nil, nil)
		sw.rm.On("GetPackagesDigest", sw.svc.Ctx, r1.RepositoryID).Return(nil, nil)
		sw.src.On("GetPackagesAvailable").Return(map[string]*hub.Package{}, nil)

		// Run test and check expectations
		err := New(sw.svc, r1, zerolog.Nop()).Run()
		assert.Nil(t, err)
		sw.assertExpectations(t)
	})

	t.Run("error registering package", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := newServicesWrapper()
		sw.rm.On("GetRemoteDigest", sw.svc.Ctx, r1).Return("", nil)
		sw.ec.On("Init", r1.RepositoryID)
		sw.rm.On("GetMetadata", r1, (*os.Root)(nil), "").Return(nil, nil)
		sw.rm.On("GetPackagesDigest", sw.svc.Ctx, r1.RepositoryID).Return(nil, nil)
		p := source.ClonePackage(p1v1)
		p.Category = hub.SkipCategoryPrediction
		sw.src.On("GetPackagesAvailable").Return(map[string]*hub.Package{
			pkg.BuildKey(p): p,
		}, nil)
		sw.pm.On("Register", sw.svc.Ctx, p).Return(tests.ErrFake)
		expectedErr := "error registering package pkg1 version 1.0.0: fake error for tests"
		sw.ec.On("Append", r1.RepositoryID, expectedErr).Return()

		// Run test and check expectations
		err := New(sw.svc, r1, zerolog.Nop()).Run()
		assert.Nil(t, err)
		sw.assertExpectations(t)
	})

	t.Run("package available but not registered because it already was (same digest)", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := newServicesWrapper()
		sw.rm.On("GetRemoteDigest", sw.svc.Ctx, r1).Return("", nil)
		sw.ec.On("Init", r1.RepositoryID)
		sw.rm.On("GetMetadata", r1, (*os.Root)(nil), "").Return(nil, nil)
		sw.rm.On("GetPackagesDigest", sw.svc.Ctx, r1.RepositoryID).Return(map[string]string{
			pkg.BuildKey(p1v1): "",
		}, nil)
		sw.src.On("GetPackagesAvailable").Return(map[string]*hub.Package{
			pkg.BuildKey(p1v1): p1v1,
		}, nil)

		// Run test and check expectations
		err := New(sw.svc, r1, zerolog.Nop()).Run()
		assert.Nil(t, err)
		sw.assertExpectations(t)
	})

	t.Run("package available but not registered because it already was (digest has not changed)", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := newServicesWrapper()
		sw.rm.On("GetRemoteDigest", sw.svc.Ctx, r1).Return("", nil)
		sw.ec.On("Init", r1.RepositoryID)
		sw.rm.On("GetMetadata", r1, (*os.Root)(nil), "").Return(nil, nil)
		sw.rm.On("GetPackagesDigest", sw.svc.Ctx, r1.RepositoryID).Return(map[string]string{
			pkg.BuildKey(p1v1): "",
		}, nil)
		p := source.ClonePackage(p1v1)
		p.Digest = hub.HasNotChanged
		sw.src.On("GetPackagesAvailable").Return(map[string]*hub.Package{
			pkg.BuildKey(p): p,
		}, nil)

		// Run test and check expectations
		err := New(sw.svc, r1, zerolog.Nop()).Run()
		assert.Nil(t, err)
		sw.assertExpectations(t)
	})

	t.Run("package available but not registered because it should be ignored", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := newServicesWrapper()
		sw.rm.On("GetRemoteDigest", sw.svc.Ctx, r1).Return("", nil)
		sw.ec.On("Init", r1.RepositoryID)
		sw.rm.On("GetMetadata", r1, (*os.Root)(nil), "").Return(&hub.RepositoryMetadata{
			Ignore: []*hub.RepositoryIgnoreEntry{
				{
					Name: p1v1.Name,
				},
			},
		}, nil)
		sw.rm.On("GetPackagesDigest", sw.svc.Ctx, r1.RepositoryID).Return(nil, nil)
		sw.src.On("GetPackagesAvailable").Return(map[string]*hub.Package{
			pkg.BuildKey(p1v1): p1v1,
		}, nil)

		// Run test and check expectations
		err := New(sw.svc, r1, zerolog.Nop()).Run()
		assert.Nil(t, err)
		sw.assertExpectations(t)
	})

	t.Run("package registered successfully", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := newServicesWrapper()
		sw.rm.On("GetRemoteDigest", sw.svc.Ctx, r1).Return("", nil)
		sw.ec.On("Init", r1.RepositoryID)
		sw.rm.On("GetMetadata", r1, (*os.Root)(nil), "").Return(nil, fmt.Errorf("error: %w", repo.ErrMetadataNotFound))
		sw.rm.On("GetPackagesDigest", sw.svc.Ctx, r1.RepositoryID).Return(nil, nil)
		p := source.ClonePackage(p1v1)
		sw.src.On("GetPackagesAvailable").Return(map[string]*hub.Package{
			pkg.BuildKey(p): p,
		}, nil)
		sw.pcc.On("Predict", p).Return(hub.UnknownCategory)
		sw.pm.On("Register", sw.svc.Ctx, p).Return(nil)

		// Run test and check expectations
		err := New(sw.svc, r1, zerolog.Nop()).Run()
		assert.Nil(t, err)
		sw.assertExpectations(t)
	})

	t.Run("package registered again because digest has changed", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := newServicesWrapper()
		sw.rm.On("GetRemoteDigest", sw.svc.Ctx, r1).Return("", nil)
		sw.ec.On("Init", r1.RepositoryID)
		sw.rm.On("GetMetadata", r1, (*os.Root)(nil), "").Return(nil, tests.ErrFake)
		expectedErr := "error getting repository metadata: fake error for tests"
		sw.ec.On("Append", r1.RepositoryID, expectedErr).Return()
		sw.rm.On("GetPackagesDigest", sw.svc.Ctx, r1.RepositoryID).Return(map[string]string{
			pkg.BuildKey(p1v1): "new digest",
		}, nil)
		p := source.ClonePackage(p1v1)
		sw.src.On("GetPackagesAvailable").Return(map[string]*hub.Package{
			pkg.BuildKey(p): p,
		}, nil)
		sw.pcc.On("Predict", p).Return(hub.UnknownCategory)
		sw.pm.On("Register", sw.svc.Ctx, p).Return(nil)

		// Run test and check expectations
		err := New(sw.svc, r1, zerolog.Nop()).Run()
		assert.Nil(t, err)
		sw.assertExpectations(t)
	})

	t.Run("two packages registered successfully", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := newServicesWrapper()
		sw.rm.On("GetRemoteDigest", sw.svc.Ctx, r1).Return("", nil)
		sw.ec.On("Init", r1.RepositoryID)
		sw.rm.On("GetMetadata", r1, (*os.Root)(nil), "").Return(nil, nil)
		sw.rm.On("GetPackagesDigest", sw.svc.Ctx, r1.RepositoryID).Return(nil, nil)
		p1 := source.ClonePackage(p1v1)
		p2 := source.ClonePackage(p2v1)
		sw.src.On("GetPackagesAvailable").Return(map[string]*hub.Package{
			pkg.BuildKey(p1): p1,
			pkg.BuildKey(p2): p2,
		}, nil)
		sw.pcc.On("Predict", p1).Return(hub.UnknownCategory)
		sw.pcc.On("Predict", p2).Return(hub.UnknownCategory)
		sw.pm.On("Register", sw.svc.Ctx, p1).Return(nil)
		sw.pm.On("Register", sw.svc.Ctx, p2).Return(nil)

		// Run test and check expectations
		err := New(sw.svc, r1, zerolog.Nop()).Run()
		assert.Nil(t, err)
		sw.assertExpectations(t)
	})

	t.Run("package category and category source set before registering", func(t *testing.T) {
		t.Parallel()

		testCases := []struct {
			desc              string
			category          hub.PackageCategory
			predictCalled     bool
			predictedCategory hub.PackageCategory
			expectedCategory  hub.PackageCategory
			expectedSource    hub.PackageCategorySource
		}{
			{
				"category provided by publisher",
				hub.PackageCategory(6),
				false,
				hub.UnknownCategory,
				hub.PackageCategory(6),
				hub.PackageCategorySourcePublisher,
			},
			{
				"category predicted",
				hub.UnknownCategory,
				true,
				hub.PackageCategory(2),
				hub.PackageCategory(2),
				hub.PackageCategorySourcePredicted,
			},
			{
				"category predicted below threshold",
				hub.UnknownCategory,
				true,
				hub.UnknownCategory,
				hub.UnknownCategory,
				hub.PackageCategorySourcePredicted,
			},
			{
				"category prediction skipped",
				hub.SkipCategoryPrediction,
				false,
				hub.UnknownCategory,
				hub.UnknownCategory,
				hub.PackageCategorySourceSkip,
			},
		}
		for _, tc := range testCases {
			t.Run(tc.desc, func(t *testing.T) {
				t.Parallel()

				// Setup services and expectations
				sw := newServicesWrapper()
				sw.rm.On("GetRemoteDigest", sw.svc.Ctx, r1).Return("", nil)
				sw.ec.On("Init", r1.RepositoryID)
				sw.rm.On("GetMetadata", r1, (*os.Root)(nil), "").Return(nil, nil)
				sw.rm.On("GetPackagesDigest", sw.svc.Ctx, r1.RepositoryID).Return(nil, nil)
				p := source.ClonePackage(p1v1)
				p.Category = tc.category
				sw.src.On("GetPackagesAvailable").Return(map[string]*hub.Package{
					pkg.BuildKey(p): p,
				}, nil)
				if tc.predictCalled {
					sw.pcc.On("Predict", p).Return(tc.predictedCategory)
				}
				var registered hub.Package
				sw.pm.On("Register", sw.svc.Ctx, p).Run(func(args mock.Arguments) {
					registered = *(args.Get(1).(*hub.Package))
				}).Return(nil)

				// Run test and check expectations
				err := New(sw.svc, r1, zerolog.Nop()).Run()
				assert.Nil(t, err)
				assert.Equal(t, tc.expectedCategory, registered.Category)
				assert.Equal(t, tc.expectedSource, registered.CategorySource)
				sw.assertExpectations(t)
			})
		}
	})

	t.Run("error unregistering package", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := newServicesWrapper()
		sw.rm.On("GetRemoteDigest", sw.svc.Ctx, r1).Return("", nil)
		sw.ec.On("Init", r1.RepositoryID)
		sw.rm.On("GetMetadata", r1, (*os.Root)(nil), "").Return(nil, nil)
		sw.rm.On("GetPackagesDigest", sw.svc.Ctx, r1.RepositoryID).Return(map[string]string{
			pkg.BuildKey(p1v1): "",
			pkg.BuildKey(p1v2): "",
		}, nil)
		sw.src.On("GetPackagesAvailable").Return(map[string]*hub.Package{
			pkg.BuildKey(p1v2): p1v2,
		}, nil)
		sw.pm.On("Unregister", sw.svc.Ctx, p1v1).Return(tests.ErrFake)
		expectedErr := "error unregistering package pkg1 version 1.0.0: fake error for tests"
		sw.ec.On("Append", r1.RepositoryID, expectedErr).Return()

		// Run test and check expectations
		err := New(sw.svc, r1, zerolog.Nop()).Run()
		assert.Nil(t, err)
		sw.assertExpectations(t)
	})

	t.Run("no packages unregistered because the are none available", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := newServicesWrapper()
		sw.rm.On("GetRemoteDigest", sw.svc.Ctx, r1).Return("", nil)
		sw.ec.On("Init", r1.RepositoryID)
		sw.rm.On("GetMetadata", r1, (*os.Root)(nil), "").Return(nil, nil)
		sw.rm.On("GetPackagesDigest", sw.svc.Ctx, r1.RepositoryID).Return(map[string]string{
			pkg.BuildKey(p1v1): "",
			pkg.BuildKey(p1v2): "",
		}, nil)
		sw.src.On("GetPackagesAvailable").Return(nil, nil)

		// Run test and check expectations
		err := New(sw.svc, r1, zerolog.Nop()).Run()
		assert.Nil(t, err)
		sw.assertExpectations(t)
	})

	t.Run("package unregistered successfully", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := newServicesWrapper()
		sw.rm.On("GetRemoteDigest", sw.svc.Ctx, r1).Return("", nil)
		sw.ec.On("Init", r1.RepositoryID)
		sw.rm.On("GetMetadata", r1, (*os.Root)(nil), "").Return(nil, nil)
		sw.rm.On("GetPackagesDigest", sw.svc.Ctx, r1.RepositoryID).Return(map[string]string{
			pkg.BuildKey(p1v1): "",
			pkg.BuildKey(p1v2): "",
		}, nil)
		sw.src.On("GetPackagesAvailable").Return(map[string]*hub.Package{
			pkg.BuildKey(p1v2): p1v2,
		}, nil)
		sw.pm.On("Unregister", sw.svc.Ctx, p1v1).Return(nil)

		// Run test and check expectations
		err := New(sw.svc, r1, zerolog.Nop()).Run()
		assert.Nil(t, err)
		sw.assertExpectations(t)
	})

	t.Run("ignored package unregistered successfully", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := newServicesWrapper()
		sw.rm.On("GetRemoteDigest", sw.svc.Ctx, r1).Return("", nil)
		sw.ec.On("Init", r1.RepositoryID)
		sw.rm.On("GetMetadata", r1, (*os.Root)(nil), "").Return(&hub.RepositoryMetadata{
			Ignore: []*hub.RepositoryIgnoreEntry{
				{
					Name:    p1v1.Name,
					Version: p1v1.Version,
				},
			},
		}, nil)
		sw.rm.On("GetPackagesDigest", sw.svc.Ctx, r1.RepositoryID).Return(map[string]string{
			pkg.BuildKey(p1v1): "",
			pkg.BuildKey(p1v2): "",
		}, nil)
		sw.src.On("GetPackagesAvailable").Return(map[string]*hub.Package{
			pkg.BuildKey(p1v1): p1v1,
			pkg.BuildKey(p1v2): p1v2,
		}, nil)
		sw.pm.On("Unregister", sw.svc.Ctx, p1v1).Return(nil)

		// Run test and check expectations
		err := New(sw.svc, r1, zerolog.Nop()).Run()
		assert.Nil(t, err)
		sw.assertExpectations(t)
	})

	t.Run("only ignored packages unregistered when no packages are available", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := newServicesWrapper()
		sw.rm.On("GetRemoteDigest", sw.svc.Ctx, r1).Return("", nil)
		sw.ec.On("Init", r1.RepositoryID)
		sw.rm.On("GetMetadata", r1, (*os.Root)(nil), "").Return(&hub.RepositoryMetadata{
			Ignore: []*hub.RepositoryIgnoreEntry{
				{
					Name:    p1v1.Name,
					Version: `^1\.0\.0$`,
				},
			},
		}, nil)
		sw.rm.On("GetPackagesDigest", sw.svc.Ctx, r1.RepositoryID).Return(map[string]string{
			pkg.BuildKey(p1v1): "",
			pkg.BuildKey(p1v2): "",
		}, nil)
		sw.src.On("GetPackagesAvailable").Return(map[string]*hub.Package{}, nil)
		sw.pm.On("Unregister", sw.svc.Ctx, p1v1).Return(nil)

		// Run test and check expectations
		err := New(sw.svc, r1, zerolog.Nop()).Run()
		assert.Nil(t, err)
		sw.assertExpectations(t)
	})

	t.Run("ignored package not unregistered when deletion protection is enabled", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		r := &hub.Repository{
			RepositoryID:               r1.RepositoryID,
			Kind:                       r1.Kind,
			URL:                        r1.URL,
			PackagesDeletionProtection: true,
		}
		sw := newServicesWrapper()
		sw.rm.On("GetRemoteDigest", sw.svc.Ctx, r).Return("", nil)
		sw.ec.On("Init", r.RepositoryID)
		sw.rm.On("GetMetadata", r, (*os.Root)(nil), "").Return(&hub.RepositoryMetadata{
			Ignore: []*hub.RepositoryIgnoreEntry{
				{
					Name: p1v1.Name,
				},
			},
		}, nil)
		sw.rm.On("GetPackagesDigest", sw.svc.Ctx, r.RepositoryID).Return(map[string]string{
			pkg.BuildKey(p1v1): "",
		}, nil)
		sw.src.On("GetPackagesAvailable").Return(map[string]*hub.Package{}, nil)

		// Run test and check expectations
		err := New(sw.svc, r, zerolog.Nop()).Run()
		assert.Nil(t, err)
		sw.assertExpectations(t)
	})

	t.Run("repository metadata provided to tracker source", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		md := &hub.RepositoryMetadata{
			Ignore: []*hub.RepositoryIgnoreEntry{
				{
					Name: p1v1.Name,
				},
			},
		}
		sw := newServicesWrapper()
		sw.svc.SetupTrackerSource = func(i *hub.TrackerSourceInput) hub.TrackerSource {
			assert.Same(t, md, i.RepositoryMetadata)
			return sw.src
		}
		sw.rm.On("GetRemoteDigest", sw.svc.Ctx, r1).Return("", nil)
		sw.ec.On("Init", r1.RepositoryID)
		sw.rm.On("GetMetadata", r1, (*os.Root)(nil), "").Return(md, nil)
		sw.rm.On("GetPackagesDigest", sw.svc.Ctx, r1.RepositoryID).Return(nil, nil)
		sw.src.On("GetPackagesAvailable").Return(map[string]*hub.Package{}, nil)

		// Run test and check expectations
		err := New(sw.svc, r1, zerolog.Nop()).Run()
		assert.Nil(t, err)
		sw.assertExpectations(t)
	})

	t.Run("error setting verified publisher flag", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := newServicesWrapper()
		sw.rm.On("GetRemoteDigest", sw.svc.Ctx, r1).Return("", nil)
		sw.ec.On("Init", r1.RepositoryID)
		sw.rm.On("GetMetadata", r1, (*os.Root)(nil), "").Return(&hub.RepositoryMetadata{
			RepositoryID: r1.RepositoryID,
		}, nil)
		sw.rm.On("GetPackagesDigest", sw.svc.Ctx, r1.RepositoryID).Return(nil, nil)
		sw.src.On("GetPackagesAvailable").Return(map[string]*hub.Package{}, nil)
		sw.rm.On("SetVerifiedPublisher", sw.svc.Ctx, r1.RepositoryID, true).Return(tests.ErrFake)
		expectedErr := "error setting verified publisher flag: error setting verified publisher flag: fake error for tests"
		sw.ec.On("Append", r1.RepositoryID, expectedErr).Return()

		// Run test and check expectations
		err := New(sw.svc, r1, zerolog.Nop()).Run()
		assert.Nil(t, err)
		sw.assertExpectations(t)
	})

	t.Run("error updating repository digest", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := newServicesWrapper()
		sw.rm.On("GetRemoteDigest", sw.svc.Ctx, r1).Return("digest", nil)
		sw.ec.On("Init", r1.RepositoryID)
		sw.rm.On("GetMetadata", r1, (*os.Root)(nil), "").Return(nil, nil)
		sw.rm.On("GetPackagesDigest", sw.svc.Ctx, r1.RepositoryID).Return(nil, nil)
		sw.src.On("GetPackagesAvailable").Return(map[string]*hub.Package{}, nil)
		sw.rm.On("UpdateDigest", sw.svc.Ctx, r1.RepositoryID, "digest").Return(tests.ErrFake)

		// Run test and check expectations
		err := New(sw.svc, r1, zerolog.Nop()).Run()
		assert.Nil(t, err)
		sw.assertExpectations(t)
	})
}

type servicesWrapper struct {
	rm  *repo.ManagerMock
	pm  *pkg.ManagerMock
	rc  *repo.ClonerMock
	ec  *repo.ErrorsCollectorMock
	hc  *tests.HTTPClientMock
	is  *img.StoreMock
	pcc *category.ClassifierMock
	src *source.Mock
	svc *hub.TrackerServices
}

func newServicesWrapper() *servicesWrapper {
	// Setup mocks
	rm := &repo.ManagerMock{}
	pm := &pkg.ManagerMock{}
	rc := &repo.ClonerMock{}
	ec := &repo.ErrorsCollectorMock{}
	hc := &tests.HTTPClientMock{}
	is := &img.StoreMock{}
	pcc := &category.ClassifierMock{}
	src := &source.Mock{}

	// Setup tracker services using mocks
	svc := &hub.TrackerServices{
		Ctx: context.Background(),
		Cfg: viper.New(),
		Rm:  rm,
		Pm:  pm,
		Rc:  rc,
		Ec:  ec,
		Hc:  hc,
		Is:  is,
		Pcc: pcc,
		SetupTrackerSource: func(i *hub.TrackerSourceInput) hub.TrackerSource {
			return src
		},
	}

	// Setup services wrapper and return it
	return &servicesWrapper{
		rm:  rm,
		pm:  pm,
		rc:  rc,
		ec:  ec,
		hc:  hc,
		is:  is,
		pcc: pcc,
		src: src,
		svc: svc,
	}
}

func (sw *servicesWrapper) assertExpectations(t *testing.T) {
	sw.rm.AssertExpectations(t)
	sw.pm.AssertExpectations(t)
	sw.rc.AssertExpectations(t)
	sw.ec.AssertExpectations(t)
	sw.hc.AssertExpectations(t)
	sw.is.AssertExpectations(t)
	sw.pcc.AssertExpectations(t)
	sw.src.AssertExpectations(t)
}
