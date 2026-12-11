package generic

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/artifacthub/hub/internal/hub"
	"github.com/artifacthub/hub/internal/pkg"
	"github.com/artifacthub/hub/internal/tests"
	"github.com/artifacthub/hub/internal/tracker/source"
	ignore "github.com/sabhiram/go-gitignore"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestTrackerSource(t *testing.T) {
	basePkg := &hub.Package{
		Version:     "1.0.0",
		Name:        "pkg1",
		DisplayName: "Package 1",
		TS:          1561735380,
		Description: "Description",
		Digest:      "0123456789",
		License:     "Apache-2.0",
		HomeURL:     "https://home.url",
		AppVersion:  "10.0.0",
		ContainersImages: []*hub.ContainerImage{
			{
				Image: "registry/test/test:latest",
			},
		},
		IsOperator: false,
		Deprecated: false,
		Keywords:   []string{"kw1", "kw2"},
		Links: []*hub.Link{
			{
				Name: "Link1",
				URL:  "https://link1.url",
			},
		},
		Readme:  "Package documentation in markdown format",
		Install: "Brief install instructions in markdown format",
		Changes: []*hub.Change{
			{
				Kind:        "added",
				Description: "feature 1",
			},
			{
				Kind:        "fixed",
				Description: "issue 1",
			},
		},
		Recommendations: []*hub.Recommendation{
			{
				URL: "https://artifacthub.io/packages/helm/artifact-hub/artifact-hub",
			},
		},
		ContainsSecurityUpdates: true,
		Prerelease:              true,
		Maintainers: []*hub.Maintainer{
			{
				Name:  "Maintainer",
				Email: "test@email.com",
			},
		},
		Provider: "Provider",
		Data: map[string]interface{}{
			"key1": "value1",
			"key2": "value2",
		},
	}
	imageData, _ := os.ReadFile("testdata/red-dot.png")

	t.Run("no packages in path", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{},
			Root:       tests.OpenRoot(t, "."),
			BasePath:   "testdata/path1",
			Svc:        sw.Svc,
		}

		// Run test and check expectations
		packages, err := NewTrackerSource(i).GetPackagesAvailable()
		assert.Equal(t, map[string]*hub.Package{}, packages)
		assert.NoError(t, err)
		sw.AssertExpectations(t)
	})

	t.Run("invalid package metadata file", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{},
			Root:       tests.OpenRoot(t, "."),
			BasePath:   "testdata/path2",
			Svc:        sw.Svc,
		}
		expectedErr := "error getting package metadata (path: testdata/path2): error unmarshaling package metadata file: yaml: line 2: did not find expected node content"
		sw.Ec.On("Append", i.Repository.RepositoryID, expectedErr).Return()

		// Run test and check expectations
		packages, err := NewTrackerSource(i).GetPackagesAvailable()
		assert.Equal(t, map[string]*hub.Package{}, packages)
		assert.NoError(t, err)
		sw.AssertExpectations(t)
	})

	t.Run("some errors found validating package metadata", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{},
			Root:       tests.OpenRoot(t, "."),
			BasePath:   "testdata/path3",
			Svc:        sw.Svc,
		}
		expectedErr := "error getting package metadata (path: testdata/path3): error validating package metadata file: 5 errors occurred:\n\t* invalid metadata: invalid version (semver expected): invalid semantic version\n\t* invalid metadata: name not provided\n\t* invalid metadata: display name not provided\n\t* invalid metadata: createdAt not provided\n\t* invalid metadata: description not provided\n\n"
		sw.Ec.On("Append", i.Repository.RepositoryID, expectedErr).Return()

		// Run test and check expectations
		packages, err := NewTrackerSource(i).GetPackagesAvailable()
		assert.Equal(t, map[string]*hub.Package{}, packages)
		assert.NoError(t, err)
		sw.AssertExpectations(t)
	})

	t.Run("falco packages must contain at least one rules file", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{Kind: hub.Falco},
			Root:       tests.OpenRoot(t, "."),
			BasePath:   "testdata/path4",
			Svc:        sw.Svc,
		}
		expectedErr := "error preparing package pkg1 version 1.0.0 data: no falco rules files found"
		sw.Ec.On("Append", i.Repository.RepositoryID, expectedErr).Return()

		// Run test and check expectations
		packages, err := NewTrackerSource(i).GetPackagesAvailable()
		assert.Equal(t, map[string]*hub.Package{}, packages)
		assert.NoError(t, err)
		sw.AssertExpectations(t)
	})

	t.Run("opa packages must contain at least one policies file", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{Kind: hub.OPA},
			Root:       tests.OpenRoot(t, "."),
			BasePath:   "testdata/path4",
			Svc:        sw.Svc,
		}
		expectedErr := "error preparing package pkg1 version 1.0.0 data: no opa policies files found"
		sw.Ec.On("Append", i.Repository.RepositoryID, expectedErr).Return()

		// Run test and check expectations
		packages, err := NewTrackerSource(i).GetPackagesAvailable()
		assert.Equal(t, map[string]*hub.Package{}, packages)
		assert.NoError(t, err)
		sw.AssertExpectations(t)
	})

	t.Run("error reading logo image, package returned anyway", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{
				Kind: hub.TBAction,
			},
			Root:     tests.OpenRoot(t, "."),
			BasePath: "testdata/path4",
			Svc:      sw.Svc,
		}
		expectedErr := "error preparing package pkg1 version 1.0.0 logo image: error reading logo image (red-dot.png): no such file or directory"
		sw.Ec.On("Append", i.Repository.RepositoryID, expectedErr).Return()

		// Run test and check expectations
		p := source.ClonePackage(basePkg)
		p.Repository = i.Repository
		packages, err := NewTrackerSource(i).GetPackagesAvailable()
		assert.Equal(t, map[string]*hub.Package{
			pkg.BuildKey(p): p,
		}, packages)
		assert.NoError(t, err)
		sw.AssertExpectations(t)
	})

	t.Run("error saving logo image, package returned anyway", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{
				Kind: hub.TBAction,
			},
			Root:     tests.OpenRoot(t, "."),
			BasePath: "testdata/path5",
			Svc:      sw.Svc,
		}
		sw.Is.On("SaveImage", sw.Svc.Ctx, imageData).Return("", tests.ErrFake)
		expectedErr := "error preparing package pkg1 version 1.0.0 logo image: error saving logo image: fake error for tests"
		sw.Ec.On("Append", i.Repository.RepositoryID, expectedErr).Return()

		// Run test and check expectations
		p := source.ClonePackage(basePkg)
		p.Repository = i.Repository
		packages, err := NewTrackerSource(i).GetPackagesAvailable()
		assert.Equal(t, map[string]*hub.Package{
			pkg.BuildKey(p): p,
		}, packages)
		assert.NoError(t, err)
		sw.AssertExpectations(t)
	})

	t.Run("opa package returned, no errors", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{
				Kind: hub.OPA,
			},
			Root:     tests.OpenRoot(t, "."),
			BasePath: "testdata/path6",
			Svc:      sw.Svc,
		}
		sw.Is.On("SaveImage", sw.Svc.Ctx, imageData).Return("logoImageID", nil)

		// Run test and check expectations
		p := source.ClonePackage(basePkg)
		p.Repository = i.Repository
		p.LogoImageID = "logoImageID"
		p.Data[OPAPoliciesKey] = map[string]string{
			"policy1.rego": "policy content\n",
		}
		packages, err := NewTrackerSource(i).GetPackagesAvailable()
		assert.Equal(t, map[string]*hub.Package{
			pkg.BuildKey(p): p,
		}, packages)
		assert.NoError(t, err)
		sw.AssertExpectations(t)
	})

	t.Run("falco package returned, no errors", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{
				Kind: hub.Falco,
			},
			Root:     tests.OpenRoot(t, "."),
			BasePath: "testdata/path7",
			Svc:      sw.Svc,
		}
		sw.Is.On("SaveImage", sw.Svc.Ctx, imageData).Return("logoImageID", nil)

		// Run test and check expectations
		p := source.ClonePackage(basePkg)
		p.Repository = i.Repository
		p.LogoImageID = "logoImageID"
		p.Data[FalcoRulesKey] = map[string]string{
			"file1-rules.yaml": "falco rules\n",
		}
		packages, err := NewTrackerSource(i).GetPackagesAvailable()
		assert.Equal(t, map[string]*hub.Package{
			pkg.BuildKey(p): p,
		}, packages)
		assert.NoError(t, err)
		sw.AssertExpectations(t)
	})

	t.Run("falco package (using logo url) returned, no errors", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{
				Kind: hub.Falco,
			},
			Root:     tests.OpenRoot(t, "."),
			BasePath: "testdata/path8",
			Svc:      sw.Svc,
		}
		sw.Is.On("DownloadAndSaveImage", sw.Svc.Ctx, "https://logo.url/red-dot.png").Return("logoImageID", nil)

		// Run test and check expectations
		p := source.ClonePackage(basePkg)
		p.Repository = i.Repository
		p.LogoURL = "https://logo.url/red-dot.png"
		p.LogoImageID = "logoImageID"
		p.Data[FalcoRulesKey] = map[string]string{
			"file1-rules.yaml": "falco rules\n",
		}
		packages, err := NewTrackerSource(i).GetPackagesAvailable()
		assert.Equal(t, map[string]*hub.Package{
			pkg.BuildKey(p): p,
		}, packages)
		assert.NoError(t, err)
		sw.AssertExpectations(t)
	})

	t.Run("opa package returned (README.md file), no errors", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{
				Kind: hub.OPA,
			},
			Root:     tests.OpenRoot(t, "."),
			BasePath: "testdata/path9",
			Svc:      sw.Svc,
		}
		sw.Is.On("SaveImage", sw.Svc.Ctx, imageData).Return("logoImageID", nil)

		// Run test and check expectations
		p := source.ClonePackage(basePkg)
		p.Repository = i.Repository
		p.LogoImageID = "logoImageID"
		p.Data[OPAPoliciesKey] = map[string]string{
			"policy1.rego": "policy content\n",
		}
		p.Readme = "# Package documentation in markdown format\n"
		packages, err := NewTrackerSource(i).GetPackagesAvailable()
		assert.Equal(t, map[string]*hub.Package{
			pkg.BuildKey(p): p,
		}, packages)
		assert.NoError(t, err)
		sw.AssertExpectations(t)
	})

	t.Run("ignored package not returned, logo not processed", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{
				Kind: hub.TBAction,
			},
			RepositoryMetadata: &hub.RepositoryMetadata{
				Ignore: []*hub.RepositoryIgnoreEntry{{Name: "pkg1", Version: `^1\.0\.0$`}},
			},
			Root:     tests.OpenRoot(t, "."),
			BasePath: "testdata/path4",
			Svc:      sw.Svc,
		}

		// Run test and check expectations
		packages, err := NewTrackerSource(i).GetPackagesAvailable()
		assert.Equal(t, map[string]*hub.Package{}, packages)
		assert.NoError(t, err)
		sw.AssertExpectations(t)
	})

	t.Run("package returned when ignore entry version does not match", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{
				Kind: hub.OPA,
			},
			RepositoryMetadata: &hub.RepositoryMetadata{
				Ignore: []*hub.RepositoryIgnoreEntry{{Name: "pkg1", Version: `^2\.0\.0$`}},
			},
			Root:     tests.OpenRoot(t, "."),
			BasePath: "testdata/path6",
			Svc:      sw.Svc,
		}
		sw.Is.On("SaveImage", sw.Svc.Ctx, imageData).Return("logoImageID", nil)

		// Run test and check expectations
		p := source.ClonePackage(basePkg)
		p.Repository = i.Repository
		p.LogoImageID = "logoImageID"
		p.Data[OPAPoliciesKey] = map[string]string{
			"policy1.rego": "policy content\n",
		}
		packages, err := NewTrackerSource(i).GetPackagesAvailable()
		assert.Equal(t, map[string]*hub.Package{
			pkg.BuildKey(p): p,
		}, packages)
		assert.NoError(t, err)
		sw.AssertExpectations(t)
	})
}

func TestTrackerSourceFilesOutsideRepository(t *testing.T) {
	t.Parallel()

	// Setup a repository with some packages that try to get files located
	// outside of it published, using both relative paths and links
	const pkgMetadata = `
version: 1.0.0
name: %s
displayName: Package
createdAt: 2019-06-28T15:23:00Z
description: Description
`
	tmpDir := t.TempDir()
	writeFile := func(name, content string) {
		t.Helper()
		filePath := filepath.Join(tmpDir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(filePath), 0o755))
		require.NoError(t, os.WriteFile(filePath, []byte(content), 0o600))
	}
	symlink := func(target, name string) {
		t.Helper()
		require.NoError(t, os.Symlink(target, filepath.Join(tmpDir, name)))
	}
	writeFile("outside/secret.yaml", "secret")
	writeFile("outside/artifacthub-pkg.yml", fmt.Sprintf(pkgMetadata, "outside"))
	writeFile("repo/shared/object.yaml", "shared object")
	writeFile("repo/pkgs/gatekeeper/artifacthub-pkg.yml", fmt.Sprintf(pkgMetadata, "gatekeeper"))
	writeFile("repo/pkgs/gatekeeper/template.yaml", "template")
	symlink("../../../outside", "repo/pkgs/gatekeeper/dir-link-outside")
	symlink("../../../outside/secret.yaml", "repo/pkgs/gatekeeper/link-outside.yaml")
	symlink("../../shared/object.yaml", "repo/pkgs/gatekeeper/link-inside.yaml")
	writeFile("repo/pkgs/kyverno/artifacthub-pkg.yml", fmt.Sprintf(pkgMetadata, "kyverno"))
	symlink("../../../outside/secret.yaml", "repo/pkgs/kyverno/kyverno.yaml")
	writeFile("repo/pkgs/logo/artifacthub-pkg.yml", fmt.Sprintf(pkgMetadata, "logo")+"logoPath: ../../../outside/secret.yaml\n")
	require.NoError(t, os.MkdirAll(filepath.Join(tmpDir, "repo", "pkgs", "linked"), 0o755))
	symlink("../../../outside/artifacthub-pkg.yml", "repo/pkgs/linked/artifacthub-pkg.yml")
	root := tests.OpenRoot(t, filepath.Join(tmpDir, "repo"))

	t.Run("gatekeeper suite", func(t *testing.T) {
		t.Parallel()

		const escapesErr = "path escapes from parent"
		testCases := []struct {
			desc            string
			object          string
			expectedContent string
			expectedErr     string
		}{
			{"file inside the repository", "../../shared/object.yaml", "shared object", ""},
			{"link to file inside the repository", "link-inside.yaml", "shared object", ""},
			{"file outside the repository", "../../../outside/secret.yaml", "", escapesErr},
			{
				"file outside the repository (absolute path)",
				filepath.Join(tmpDir, "outside", "secret.yaml"),
				"",
				"no such file or directory",
			},
			{"file in linked directory outside the repository", "dir-link-outside/secret.yaml", "", escapesErr},
			{"link to file outside the repository", "link-outside.yaml", "", escapesErr},
		}
		for _, tc := range testCases {
			t.Run(tc.desc, func(t *testing.T) {
				// Subtests share the suite file, so they cannot run in parallel
				for _, field := range []string{"constraint: %q", "cases: [{name: case1, object: %q}]"} {
					suite := fmt.Sprintf("tests: [{name: test1, "+field+"}]", tc.object)
					writeFile("repo/pkgs/gatekeeper/suite.yaml", suite)

					md, err := pkg.GetPackageMetadata(hub.Gatekeeper, root, "pkgs/gatekeeper/artifacthub-pkg")
					require.NoError(t, err)
					p, err := PreparePackage(&hub.Repository{Kind: hub.Gatekeeper}, md, root, "pkgs/gatekeeper")
					if tc.expectedErr != "" {
						assert.ErrorContains(t, err, tc.expectedErr)
						assert.Nil(t, p)
						continue
					}
					require.NoError(t, err)
					examples := p.Data[GatekeeperExamplesKey].([]*GKExample)
					assert.Equal(t, tc.expectedContent, examples[0].Cases[0].Content)
				}
			})
		}
	})

	t.Run("kyverno policy", func(t *testing.T) {
		t.Parallel()

		// Policy file is a link to a file outside the repository
		md, err := pkg.GetPackageMetadata(hub.Kyverno, root, "pkgs/kyverno/artifacthub-pkg")
		require.NoError(t, err)
		p, err := PreparePackage(&hub.Repository{Kind: hub.Kyverno}, md, root, "pkgs/kyverno")
		assert.ErrorContains(t, err, "path escapes from parent")
		assert.Nil(t, p)

		// Policy file located using a name that points outside the repository
		// (the name would not pass the metadata validation anyway)
		md.Name = "../../../outside/secret"
		p, err = PreparePackage(&hub.Repository{Kind: hub.Kyverno}, md, root, "pkgs/kyverno")
		assert.ErrorContains(t, err, "path escapes from parent")
		assert.Nil(t, p)
	})

	t.Run("logo image and package metadata file", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{
				Kind: hub.Keptn,
			},
			Root:     root,
			BasePath: "pkgs",
			Svc:      sw.Svc,
		}
		sw.Ec.On("Append", i.Repository.RepositoryID, mock.MatchedBy(func(err string) bool {
			return strings.HasPrefix(err, "error preparing package logo version 1.0.0 logo image: error reading logo image (../../../outside/secret.yaml): path escapes")
		})).Return()
		sw.Ec.On("Append", i.Repository.RepositoryID, mock.MatchedBy(func(err string) bool {
			return strings.HasPrefix(err, "error getting package metadata (path: pkgs/linked): error reading package metadata file: path escapes")
		})).Return()

		// Run test and check expectations (the package whose metadata file is
		// a link to a file outside the repository is not returned)
		packages, err := NewTrackerSource(i).GetPackagesAvailable()
		require.NoError(t, err)
		require.Len(t, packages, 3)
		for _, name := range []string{"gatekeeper", "kyverno", "logo"} {
			p := packages[name+"@1.0.0"]
			require.NotNil(t, p)
			assert.Equal(t, "/"+name, p.RelativePath)
			assert.Empty(t, p.LogoImageID)
		}
		sw.AssertExpectations(t)
	})

	t.Run("packages path is a link", func(t *testing.T) {
		t.Parallel()

		// Setup a repository with a link to a directory outside of it that
		// contains a package, and another one to its own packages directory
		linksDir := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(linksDir, "repo"), 0o755))
		require.NoError(t, os.CopyFS(filepath.Join(linksDir, "repo", "pkgs"), os.DirFS("testdata/path1")))
		require.NoError(t, os.CopyFS(filepath.Join(linksDir, "outside"), os.DirFS("testdata/path1")))
		writePkgMetadata := func(dir, name string) {
			t.Helper()
			require.NoError(t, os.MkdirAll(filepath.Join(linksDir, dir), 0o755))
			require.NoError(t, os.WriteFile(
				filepath.Join(linksDir, dir, "artifacthub-pkg.yml"),
				[]byte(fmt.Sprintf(pkgMetadata, name)),
				0o600,
			))
		}
		writePkgMetadata("repo/pkgs/pkg1", "pkg1")
		writePkgMetadata("outside/pkg1", "outside")
		require.NoError(t, os.Symlink("../outside", filepath.Join(linksDir, "repo", "link-outside")))
		require.NoError(t, os.Symlink("pkgs", filepath.Join(linksDir, "repo", "link-inside")))

		testCases := []struct {
			basePath         string
			expectedPackages []string
		}{
			{"pkgs", []string{"pkg1@1.0.0"}},
			{"link-inside", []string{"pkg1@1.0.0"}},
			{"link-outside", nil},
			{"link-outside/pkg1", nil},
		}
		for _, tc := range testCases {
			t.Run(tc.basePath, func(t *testing.T) {
				t.Parallel()

				// Setup services and expectations
				sw := source.NewTestsServicesWrapper()
				i := &hub.TrackerSourceInput{
					Repository: &hub.Repository{
						Kind: hub.Keptn,
					},
					Root:     tests.OpenRoot(t, filepath.Join(linksDir, "repo")),
					BasePath: tc.basePath,
					Svc:      sw.Svc,
				}

				// Run test and check expectations
				packages, err := NewTrackerSource(i).GetPackagesAvailable()
				require.NoError(t, err)
				assert.ElementsMatch(t, tc.expectedPackages, slices.Collect(maps.Keys(packages)))
				sw.AssertExpectations(t)
			})
		}
	})
}

func TestPrepareKyvernoPolicyFileName(t *testing.T) {
	t.Parallel()

	// Setup two packages whose policy file is named after their directory:
	// one located in a subdirectory of the root and another one in the root
	tmpDir := t.TempDir()
	for _, dir := range []string{"policy-root", "policy-root/policy-sub"} {
		require.NoError(t, os.MkdirAll(filepath.Join(tmpDir, dir), 0o755))
		policyFile := filepath.Join(tmpDir, dir, filepath.Base(dir)+".yaml")
		require.NoError(t, os.WriteFile(policyFile, []byte(dir), 0o600))
	}
	root := tests.OpenRoot(t, filepath.Join(tmpDir, "policy-root"))
	md := &hub.PackageMetadata{
		Version:     "1.0.0",
		Name:        "pkg1",
		DisplayName: "Package 1",
		CreatedAt:   "2019-06-28T15:23:00Z",
		Description: "Description",
	}

	for pkgPath, expectedPolicy := range map[string]string{
		".":          "policy-root",
		"policy-sub": "policy-root/policy-sub",
	} {
		p, err := PreparePackage(&hub.Repository{Kind: hub.Kyverno}, md, root, pkgPath)
		require.NoError(t, err)
		assert.Equal(t, expectedPolicy, p.Data[KyvernoPolicyKey])
	}
}

func TestGetFilesWithSuffix(t *testing.T) {
	t.Parallel()

	// Setup a directory with some files, one of them located in a directory
	// whose name is not valid (not UTF-8 encoded), when the file system
	// allows creating it
	tmpDir := t.TempDir()
	writeFile := func(name, content string) error {
		filePath := filepath.Join(tmpDir, name)
		if err := os.MkdirAll(filepath.Dir(filePath), 0o755); err != nil {
			return err
		}
		return os.WriteFile(filePath, []byte(content), 0o600)
	}
	require.NoError(t, writeFile("file1.rego", "file1"))
	require.NoError(t, writeFile("file2.txt", "file2"))
	require.NoError(t, writeFile("sub/file3.rego", "file3"))
	require.NoError(t, writeFile("sub/ignored.rego", "ignored"))
	_ = writeFile("invalid\xff/file4.rego", "file4")

	files, err := GetFilesWithSuffix(
		".rego",
		tests.OpenRoot(t, tmpDir),
		".",
		ignore.CompileIgnoreLines("sub/ignored.rego"),
	)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{
		"file1.rego":     "file1",
		"sub/file3.rego": "file3",
	}, files)

	_, err = GetFilesWithSuffix(".rego", tests.OpenRoot(t, tmpDir), "not-exists", nil)
	assert.ErrorIs(t, err, os.ErrNotExist)
}

func TestFilesSizeLimit(t *testing.T) {
	t.Parallel()

	// Setup a package with a file slightly larger than half of the maximum
	// total size allowed, plus some references to it
	tmpDir := t.TempDir()
	f, err := os.Create(filepath.Join(tmpDir, "large.yaml"))
	require.NoError(t, err)
	require.NoError(t, f.Truncate(maxFilesSize/2+1))
	require.NoError(t, f.Close())
	require.NoError(t, os.Symlink("large.yaml", filepath.Join(tmpDir, "link.yaml")))
	require.NoError(t, os.WriteFile(filepath.Join(tmpDir, "template.yaml"), []byte("template"), 0o600))
	root := tests.OpenRoot(t, tmpDir)
	writeSuite := func(objects ...string) {
		t.Helper()
		cases := make([]string, 0, len(objects))
		for _, object := range objects {
			cases = append(cases, fmt.Sprintf("{name: case, object: %q}", object))
		}
		suite := fmt.Sprintf("tests: [{name: test1, cases: [%s]}]", strings.Join(cases, ", "))
		require.NoError(t, os.WriteFile(filepath.Join(tmpDir, "suite.yaml"), []byte(suite), 0o600))
	}

	t.Run("files with suffix", func(t *testing.T) {
		t.Parallel()
		files, err := GetFilesWithSuffix(".yaml", root, ".", ignore.CompileIgnoreLines("link.yaml", "suite.yaml"))
		require.NoError(t, err)
		assert.Len(t, files, 2)
		_, err = GetFilesWithSuffix(".yaml", root, ".", ignore.CompileIgnoreLines("suite.yaml"))
		assert.ErrorIs(t, err, ErrFilesSizeLimitExceeded)
	})

	t.Run("gatekeeper examples", func(t *testing.T) {
		t.Parallel()
		writeSuite("large.yaml")
		data, err := prepareGatekeeperData(root, ".")
		require.NoError(t, err)
		assert.Len(t, data[GatekeeperExamplesKey].([]*GKExample)[0].Cases, 1)
		writeSuite("large.yaml", "large.yaml")
		_, err = prepareGatekeeperData(root, ".")
		assert.ErrorIs(t, err, ErrFilesSizeLimitExceeded)

		// Empty suites and cases are ignored
		for _, suite := range []string{"", "tests: [{name: test1, cases: [null]}]"} {
			require.NoError(t, os.WriteFile(filepath.Join(tmpDir, "suite.yaml"), []byte(suite), 0o600))
			data, err = prepareGatekeeperData(root, ".")
			require.NoError(t, err)
			assert.Empty(t, data[GatekeeperExamplesKey])
		}
	})
}
