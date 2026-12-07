package oci

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"runtime"
	"strings"
	"testing"

	"github.com/artifacthub/hub/internal/limits"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	v1empty "github.com/google/go-containerregistry/pkg/v1/empty"
	ggcrremote "github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	csoci "github.com/sigstore/cosign/v3/pkg/oci"
	csremote "github.com/sigstore/cosign/v3/pkg/oci/remote"
	cstypes "github.com/sigstore/cosign/v3/pkg/types"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	oraserdef "oras.land/oras-go/v2/errdef"
)

// registryRepositoryMock is a test double for registryRepository.
type registryRepositoryMock struct {
	fetch func(ctx context.Context, target ocispec.Descriptor) (io.ReadCloser, error)

	fetchReference func(
		ctx context.Context,
		reference string,
	) (ocispec.Descriptor, io.ReadCloser, error)
}

// Fetch implements the registryRepository interface.
func (m *registryRepositoryMock) Fetch(
	ctx context.Context,
	target ocispec.Descriptor,
) (io.ReadCloser, error) {
	return m.fetch(ctx, target)
}

// FetchReference implements the registryRepository interface.
func (m *registryRepositoryMock) FetchReference(
	ctx context.Context,
	reference string,
) (ocispec.Descriptor, io.ReadCloser, error) {
	return m.fetchReference(ctx, reference)
}

// newMockRepositoryFactory returns a registryRepositoryFactory that always
// returns the provided mock.
func newMockRepositoryFactory(repo registryRepository) registryRepositoryFactory {
	return func(_ name.Reference, _ string, _ string) (registryRepository, error) {
		return repo, nil
	}
}

// signaturesMock is a test double for cosign signatures.
type signaturesMock struct {
	v1.Image
	get func() ([]csoci.Signature, error)
}

// Get implements the cosign signatures interface.
func (m *signaturesMock) Get() ([]csoci.Signature, error) {
	return m.get()
}

// signedEntityMock is a test double for a cosign signed entity.
type signedEntityMock struct {
	digest     func() (v1.Hash, error)
	signatures func() (csoci.Signatures, error)
}

// Attachment implements the cosign signed entity interface.
func (m *signedEntityMock) Attachment(_ string) (csoci.File, error) {
	return nil, nil
}

// Attestations implements the cosign signed entity interface.
func (m *signedEntityMock) Attestations() (csoci.Signatures, error) {
	return nil, nil
}

// Digest implements the cosign signed entity interface.
func (m *signedEntityMock) Digest() (v1.Hash, error) {
	if m.digest != nil {
		return m.digest()
	}
	return v1.Hash{Algorithm: "sha256", Hex: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}, nil
}

// Signatures implements the cosign signed entity interface.
func (m *signedEntityMock) Signatures() (csoci.Signatures, error) {
	return m.signatures()
}

// TestHasCosignSignature verifies signature lookup behavior.
func TestHasCosignSignature(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("returns false when the artifact is not found", func(t *testing.T) {
		t.Parallel()

		sc := &SignatureChecker{
			getSignedEntity: func(
				_ name.Reference,
				_ ...csremote.Option,
			) (csoci.SignedEntity, error) {
				return nil, csremote.NewEntityNotFoundError(assert.AnError)
			},
		}

		hasSignature, err := sc.HasCosignSignature(ctx, "registry.io/ns/repo:1.0.0", "", "")
		require.NoError(t, err)
		assert.False(t, hasSignature)
	})

	t.Run("returns signature lookup errors", func(t *testing.T) {
		t.Parallel()

		sc := &SignatureChecker{
			getSignedEntity: func(
				_ name.Reference,
				_ ...csremote.Option,
			) (csoci.SignedEntity, error) {
				return nil, assert.AnError
			},
		}

		hasSignature, err := sc.HasCosignSignature(ctx, "registry.io/ns/repo:1.0.0", "", "")
		require.Error(t, err)
		assert.ErrorIs(t, err, assert.AnError)
		assert.False(t, hasSignature)
	})

	t.Run("returns signatures retrieval errors", func(t *testing.T) {
		t.Parallel()

		sc := &SignatureChecker{
			getSignedEntity: func(
				_ name.Reference,
				_ ...csremote.Option,
			) (csoci.SignedEntity, error) {
				return &signedEntityMock{
					signatures: func() (csoci.Signatures, error) {
						return nil, assert.AnError
					},
				}, nil
			},
		}

		hasSignature, err := sc.HasCosignSignature(ctx, "registry.io/ns/repo:1.0.0", "", "")
		require.Error(t, err)
		assert.ErrorIs(t, err, assert.AnError)
		assert.False(t, hasSignature)
	})

	t.Run("returns signatures list retrieval errors", func(t *testing.T) {
		t.Parallel()

		sc := &SignatureChecker{
			getSignedEntity: func(
				_ name.Reference,
				_ ...csremote.Option,
			) (csoci.SignedEntity, error) {
				return &signedEntityMock{
					signatures: func() (csoci.Signatures, error) {
						return &signaturesMock{
							Image: v1empty.Image,
							get: func() ([]csoci.Signature, error) {
								return nil, assert.AnError
							},
						}, nil
					},
				}, nil
			},
		}

		hasSignature, err := sc.HasCosignSignature(ctx, "registry.io/ns/repo:1.0.0", "", "")
		require.Error(t, err)
		assert.ErrorIs(t, err, assert.AnError)
		assert.False(t, hasSignature)
	})

	t.Run("returns false when no signatures are available", func(t *testing.T) {
		t.Parallel()

		sc := &SignatureChecker{
			getManifest: func(
				_ name.Reference,
				_ ...ggcrremote.Option,
			) (*v1.Manifest, error) {
				// Return a manifest for an attestation (not a signature)
				return &v1.Manifest{
					Annotations: map[string]string{
						csremote.BundlePredicateType: "https://slsa.dev/provenance/v1",
					},
				}, nil
			},
			getReferrers: func(
				_ name.Digest,
				_ string,
				_ ...csremote.Option,
			) (*v1.IndexManifest, error) {
				return &v1.IndexManifest{
					Manifests: []v1.Descriptor{{
						ArtifactType: "application/vnd.dev.sigstore.bundle.v0.3+json",
						Digest: v1.Hash{
							Algorithm: "sha256",
							Hex:       "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
						},
					}},
				}, nil
			},
			getSignedEntity: func(
				_ name.Reference,
				_ ...csremote.Option,
			) (csoci.SignedEntity, error) {
				return &signedEntityMock{
					signatures: func() (csoci.Signatures, error) {
						return &signaturesMock{
							Image: v1empty.Image,
							get: func() ([]csoci.Signature, error) {
								return []csoci.Signature{}, nil
							},
						}, nil
					},
				}, nil
			},
		}

		hasSignature, err := sc.HasCosignSignature(ctx, "registry.io/ns/repo:1.0.0", "", "")
		require.NoError(t, err)
		assert.False(t, hasSignature)
	})

	t.Run("returns true when signatures are available via tags", func(t *testing.T) {
		t.Parallel()

		// getReferrers is nil; if the code mistakenly fell through to the
		// referrers path it would panic, confirming the short-circuit.
		sc := &SignatureChecker{
			getSignedEntity: func(
				_ name.Reference,
				_ ...csremote.Option,
			) (csoci.SignedEntity, error) {
				return &signedEntityMock{
					signatures: func() (csoci.Signatures, error) {
						return &signaturesMock{
							Image: v1empty.Image,
							get: func() ([]csoci.Signature, error) {
								return []csoci.Signature{nil}, nil
							},
						}, nil
					},
				}, nil
			},
		}

		hasSignature, err := sc.HasCosignSignature(ctx, "registry.io/ns/repo:1.0.0", "", "")
		require.NoError(t, err)
		assert.True(t, hasSignature)
	})

	t.Run("returns true when signatures are available via referrers", func(t *testing.T) {
		t.Parallel()

		sc := &SignatureChecker{
			getManifest: func(
				_ name.Reference,
				_ ...ggcrremote.Option,
			) (*v1.Manifest, error) {
				return &v1.Manifest{
					Annotations: map[string]string{
						csremote.BundlePredicateType: cstypes.CosignSignPredicateType,
					},
				}, nil
			},
			getReferrers: func(
				_ name.Digest,
				_ string,
				_ ...csremote.Option,
			) (*v1.IndexManifest, error) {
				return &v1.IndexManifest{
					Manifests: []v1.Descriptor{{
						ArtifactType: "application/vnd.dev.sigstore.bundle.v0.3+json",
						Digest: v1.Hash{
							Algorithm: "sha256",
							Hex:       "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
						},
					}},
				}, nil
			},
			getSignedEntity: func(
				_ name.Reference,
				_ ...csremote.Option,
			) (csoci.SignedEntity, error) {
				return &signedEntityMock{
					signatures: func() (csoci.Signatures, error) {
						return &signaturesMock{
							Image: v1empty.Image,
							get: func() ([]csoci.Signature, error) {
								return []csoci.Signature{}, nil
							},
						}, nil
					},
				}, nil
			},
		}

		hasSignature, err := sc.HasCosignSignature(ctx, "registry.io/ns/repo:1.0.0", "", "")
		require.NoError(t, err)
		assert.True(t, hasSignature)
	})

	t.Run("returns true when signatures are available via referrers using old artifact type", func(t *testing.T) {
		t.Parallel()

		sc := &SignatureChecker{
			getReferrers: func(
				_ name.Digest,
				_ string,
				_ ...csremote.Option,
			) (*v1.IndexManifest, error) {
				return &v1.IndexManifest{
					Manifests: []v1.Descriptor{{
						ArtifactType: cosignSigArtifactType,
					}},
				}, nil
			},
			getSignedEntity: func(
				_ name.Reference,
				_ ...csremote.Option,
			) (csoci.SignedEntity, error) {
				return &signedEntityMock{
					signatures: func() (csoci.Signatures, error) {
						return &signaturesMock{
							Image: v1empty.Image,
							get: func() ([]csoci.Signature, error) {
								return []csoci.Signature{}, nil
							},
						}, nil
					},
				}, nil
			},
		}

		hasSignature, err := sc.HasCosignSignature(ctx, "registry.io/ns/repo:1.0.0", "", "")
		require.NoError(t, err)
		assert.True(t, hasSignature)
	})

	t.Run("returns referrers check errors", func(t *testing.T) {
		t.Parallel()

		sc := &SignatureChecker{
			getReferrers: func(
				_ name.Digest,
				_ string,
				_ ...csremote.Option,
			) (*v1.IndexManifest, error) {
				return nil, assert.AnError
			},
			getSignedEntity: func(
				_ name.Reference,
				_ ...csremote.Option,
			) (csoci.SignedEntity, error) {
				return &signedEntityMock{
					signatures: func() (csoci.Signatures, error) {
						return &signaturesMock{
							Image: v1empty.Image,
							get: func() ([]csoci.Signature, error) {
								return []csoci.Signature{}, nil
							},
						}, nil
					},
				}, nil
			},
		}

		hasSignature, err := sc.HasCosignSignature(ctx, "registry.io/ns/repo:1.0.0", "", "")
		require.Error(t, err)
		assert.ErrorIs(t, err, assert.AnError)
		assert.False(t, hasSignature)
	})

	t.Run("returns manifest retrieval errors during referrers check", func(t *testing.T) {
		t.Parallel()

		sc := &SignatureChecker{
			getManifest: func(
				_ name.Reference,
				_ ...ggcrremote.Option,
			) (*v1.Manifest, error) {
				return nil, assert.AnError
			},
			getReferrers: func(
				_ name.Digest,
				_ string,
				_ ...csremote.Option,
			) (*v1.IndexManifest, error) {
				return &v1.IndexManifest{
					Manifests: []v1.Descriptor{{
						ArtifactType: "application/vnd.dev.sigstore.bundle.v0.3+json",
						Digest: v1.Hash{
							Algorithm: "sha256",
							Hex:       "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
						},
					}},
				}, nil
			},
			getSignedEntity: func(
				_ name.Reference,
				_ ...csremote.Option,
			) (csoci.SignedEntity, error) {
				return &signedEntityMock{
					signatures: func() (csoci.Signatures, error) {
						return &signaturesMock{
							Image: v1empty.Image,
							get: func() ([]csoci.Signature, error) {
								return []csoci.Signature{}, nil
							},
						}, nil
					},
				}, nil
			},
		}

		hasSignature, err := sc.HasCosignSignature(ctx, "registry.io/ns/repo:1.0.0", "", "")
		require.Error(t, err)
		assert.ErrorIs(t, err, assert.AnError)
		assert.False(t, hasSignature)
	})

	t.Run("returns digest retrieval errors during referrers check", func(t *testing.T) {
		t.Parallel()

		sc := &SignatureChecker{
			getSignedEntity: func(
				_ name.Reference,
				_ ...csremote.Option,
			) (csoci.SignedEntity, error) {
				return &signedEntityMock{
					digest: func() (v1.Hash, error) {
						return v1.Hash{}, assert.AnError
					},
					signatures: func() (csoci.Signatures, error) {
						return &signaturesMock{
							Image: v1empty.Image,
							get: func() ([]csoci.Signature, error) {
								return []csoci.Signature{}, nil
							},
						}, nil
					},
				}, nil
			},
		}

		hasSignature, err := sc.HasCosignSignature(ctx, "registry.io/ns/repo:1.0.0", "", "")
		require.Error(t, err)
		assert.ErrorIs(t, err, assert.AnError)
		assert.False(t, hasSignature)
	})

	t.Run("returns errors for invalid references", func(t *testing.T) {
		t.Parallel()

		sc := &SignatureChecker{}
		hasSignature, err := sc.HasCosignSignature(ctx, "%%%%", "", "")
		require.Error(t, err)
		assert.False(t, hasSignature)
	})

}

// TestPrepareRegistryCredentials verifies credential precedence and Docker Hub
// fallback behavior.
func TestPrepareRegistryCredentials(t *testing.T) {
	t.Parallel()

	cfg := viper.New()
	cfg.Set("creds.dockerPassword", "pass")
	cfg.Set("creds.dockerUsername", "user")

	dockerHubRef, err := name.ParseReference("docker.io/library/nginx:latest")
	require.NoError(t, err)

	nonDockerHubRef, err := name.ParseReference("ghcr.io/org/repo:1.0.0")
	require.NoError(t, err)

	t.Run("provided credentials have preference", func(t *testing.T) {
		t.Parallel()

		username, password := prepareRegistryCredentials(cfg, dockerHubRef, "provided-user", "provided-pass")
		assert.Equal(t, "provided-user", username)
		assert.Equal(t, "provided-pass", password)
	})

	t.Run("docker hub credentials fall back to config", func(t *testing.T) {
		t.Parallel()

		username, password := prepareRegistryCredentials(cfg, dockerHubRef, "", "")
		assert.Equal(t, "user", username)
		assert.Equal(t, "pass", password)
	})

	t.Run("non docker hub registries do not use docker hub credentials", func(t *testing.T) {
		t.Parallel()

		username, password := prepareRegistryCredentials(cfg, nonDockerHubRef, "", "")
		assert.Empty(t, username)
		assert.Empty(t, password)
	})
}

// testMaxLayerSize is the maximum layer size used when pulling layers in tests.
const testMaxLayerSize = 1 << 10

// TestPullLayer verifies layer retrieval through the ORAS repository client.
func TestPullLayer(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("returns artifact not found when the manifest is not available", func(t *testing.T) {
		t.Parallel()

		p := &Puller{
			newRepository: newMockRepositoryFactory(&registryRepositoryMock{
				fetchReference: func(
					_ context.Context,
					_ string,
				) (ocispec.Descriptor, io.ReadCloser, error) {
					return ocispec.Descriptor{}, nil, oraserdef.ErrNotFound
				},
			}),
		}

		_, _, err := p.PullLayer(ctx, "registry.io/ns/repo:1.0.0", "application/test", "", "", testMaxLayerSize)
		assert.ErrorIs(t, err, ErrArtifactNotFound)
	})

	t.Run("returns error for invalid references", func(t *testing.T) {
		t.Parallel()

		p := &Puller{}
		_, _, err := p.PullLayer(ctx, "%%%%", "application/test", "", "", testMaxLayerSize)
		require.Error(t, err)
	})

	t.Run("returns the requested layer when it is present", func(t *testing.T) {
		t.Parallel()

		layer := ocispec.Descriptor{
			Digest:    digest.Digest("sha256:d34db33f"),
			MediaType: "application/test",
			Size:      4,
		}
		manifest := []byte(`{
			"schemaVersion": 2,
			"config": {
				"digest": "sha256:c0ffee",
				"mediaType": "application/vnd.oci.empty.v1+json",
				"size": 2
			},
			"layers": [
				{
					"digest": "sha256:d34db33f",
					"mediaType": "application/test",
					"size": 4
				}
			]
		}`)

		p := &Puller{
			newRepository: newMockRepositoryFactory(&registryRepositoryMock{
				fetch: func(_ context.Context, target ocispec.Descriptor) (io.ReadCloser, error) {
					assert.Equal(t, layer.Digest, target.Digest)
					return io.NopCloser(bytes.NewReader([]byte("data"))), nil
				},
				fetchReference: func(
					_ context.Context,
					reference string,
				) (ocispec.Descriptor, io.ReadCloser, error) {
					assert.Equal(t, "1.0.0", reference)
					return ocispec.Descriptor{
						Digest:    digest.Digest("sha256:cafebabe"),
						MediaType: ocispec.MediaTypeImageManifest,
					}, io.NopCloser(bytes.NewReader(manifest)), nil
				},
			}),
		}

		desc, data, err := p.PullLayer(ctx, "registry.io/ns/repo:1.0.0", "application/test", "", "", testMaxLayerSize)
		require.NoError(t, err)
		assert.Equal(t, layer, desc)
		assert.Equal(t, []byte("data"), data)
	})

	t.Run("returns layer not found when no layer matches the media type", func(t *testing.T) {
		t.Parallel()

		manifest := []byte(`{
			"schemaVersion": 2,
			"config": {
				"digest": "sha256:c0ffee",
				"mediaType": "application/vnd.oci.empty.v1+json",
				"size": 2
			},
			"layers": [
				{
					"digest": "sha256:d34db33f",
					"mediaType": "application/other",
					"size": 4
				}
			]
		}`)

		p := &Puller{
			newRepository: newMockRepositoryFactory(&registryRepositoryMock{
				fetchReference: func(
					_ context.Context,
					_ string,
				) (ocispec.Descriptor, io.ReadCloser, error) {
					return ocispec.Descriptor{
						Digest:    digest.Digest("sha256:cafebabe"),
						MediaType: ocispec.MediaTypeImageManifest,
					}, io.NopCloser(bytes.NewReader(manifest)), nil
				},
			}),
		}

		_, _, err := p.PullLayer(ctx, "registry.io/ns/repo:1.0.0", "application/test", "", "", testMaxLayerSize)
		assert.ErrorIs(t, err, ErrLayerNotFound)
	})

	t.Run("traverses indexes to find the requested layer", func(t *testing.T) {
		t.Parallel()

		index := []byte(`{
			"schemaVersion": 2,
			"mediaType": "application/vnd.oci.image.index.v1+json",
			"manifests": [
				{
					"digest": "sha256:d34db33f",
					"mediaType": "application/vnd.oci.image.manifest.v1+json",
					"size": 4
				}
			]
		}`)
		layer := ocispec.Descriptor{
			Digest:    digest.Digest("sha256:5eed5eed"),
			MediaType: "application/test",
			Size:      4,
		}
		manifest := []byte(`{
			"schemaVersion": 2,
			"mediaType": "application/vnd.oci.image.manifest.v1+json",
			"config": {
				"digest": "sha256:c0ffee",
				"mediaType": "application/vnd.oci.empty.v1+json",
				"size": 2
			},
			"layers": [
				{
					"digest": "sha256:5eed5eed",
					"mediaType": "application/test",
					"size": 4
				}
			]
		}`)

		p := &Puller{
			newRepository: newMockRepositoryFactory(&registryRepositoryMock{
				fetch: func(_ context.Context, target ocispec.Descriptor) (io.ReadCloser, error) {
					switch target.Digest {
					case digest.Digest("sha256:d34db33f"):
						return io.NopCloser(bytes.NewReader(manifest)), nil
					case layer.Digest:
						return io.NopCloser(bytes.NewReader([]byte("data"))), nil
					default:
						return nil, assert.AnError
					}
				},
				fetchReference: func(
					_ context.Context,
					reference string,
				) (ocispec.Descriptor, io.ReadCloser, error) {
					assert.Equal(t, "1.0.0", reference)
					return ocispec.Descriptor{
						Digest:    digest.Digest("sha256:index"),
						MediaType: ocispec.MediaTypeImageIndex,
					}, io.NopCloser(bytes.NewReader(index)), nil
				},
			}),
		}

		desc, data, err := p.PullLayer(ctx, "registry.io/ns/repo:1.0.0", "application/test", "", "", testMaxLayerSize)
		require.NoError(t, err)
		assert.Equal(t, layer, desc)
		assert.Equal(t, []byte("data"), data)
	})

	t.Run("detects cycles in descriptor graph and returns layer not found", func(t *testing.T) {
		t.Parallel()

		// An index whose only child has the same digest as the index itself,
		// creating a cycle that the visited map should break.
		cyclicIndex := []byte(`{
			"schemaVersion": 2,
			"mediaType": "application/vnd.oci.image.index.v1+json",
			"manifests": [
				{
					"digest": "sha256:cyclic",
					"mediaType": "application/vnd.oci.image.index.v1+json",
					"size": 4
				}
			]
		}`)

		p := &Puller{
			newRepository: newMockRepositoryFactory(&registryRepositoryMock{
				fetch: func(_ context.Context, _ ocispec.Descriptor) (io.ReadCloser, error) {
					return io.NopCloser(bytes.NewReader(cyclicIndex)), nil
				},
				fetchReference: func(
					_ context.Context,
					_ string,
				) (ocispec.Descriptor, io.ReadCloser, error) {
					return ocispec.Descriptor{
						Digest:    digest.Digest("sha256:cyclic"),
						MediaType: ocispec.MediaTypeImageIndex,
					}, io.NopCloser(bytes.NewReader(cyclicIndex)), nil
				},
			}),
		}

		_, _, err := p.PullLayer(ctx, "registry.io/ns/repo:1.0.0", "application/test", "", "", testMaxLayerSize)
		assert.ErrorIs(t, err, ErrLayerNotFound)
	})

	t.Run("does not read manifests larger than the limit", func(t *testing.T) {
		t.Parallel()

		testCases := []struct {
			name         string
			declaredSize int64
			manifest     []byte
		}{
			{
				name:         "size declared",
				declaredSize: maxManifestSize + 1,
				manifest:     nil,
			},
			{
				name:         "size received",
				declaredSize: 0,
				manifest:     make([]byte, maxManifestSize+1),
			},
		}
		for _, tc := range testCases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				manifestReader := &countingReader{r: bytes.NewReader(tc.manifest)}
				p := &Puller{
					newRepository: newMockRepositoryFactory(&registryRepositoryMock{
						fetchReference: func(
							_ context.Context,
							_ string,
						) (ocispec.Descriptor, io.ReadCloser, error) {
							return ocispec.Descriptor{
								Digest:    digest.Digest("sha256:cafebabe"),
								MediaType: ocispec.MediaTypeImageManifest,
								Size:      tc.declaredSize,
							}, io.NopCloser(manifestReader), nil
						},
					}),
				}

				_, _, err := p.PullLayer(ctx, "registry.io/ns/repo:1.0.0", "application/test", "", "", testMaxLayerSize)
				require.ErrorIs(t, err, limits.ErrContentTooLarge)
				assert.LessOrEqual(t, manifestReader.n, int64(maxManifestSize+1))
				if tc.manifest == nil {
					assert.Zero(t, manifestReader.n)
				}
			})
		}
	})

	t.Run("does not pull layers larger than the limit", func(t *testing.T) {
		t.Parallel()

		testCases := []struct {
			name         string
			declaredSize int64
			content      []byte
			fetched      bool
		}{
			{
				name:         "size declared",
				declaredSize: testMaxLayerSize + 1,
				content:      []byte("data"),
				fetched:      false,
			},
			{
				name:         "size received",
				declaredSize: 4,
				content:      make([]byte, 10*testMaxLayerSize),
				fetched:      true,
			},
		}
		for _, tc := range testCases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				manifest := fmt.Appendf(nil, `{
					"schemaVersion": 2,
					"config": {
						"digest": "sha256:c0ffee",
						"mediaType": "application/vnd.oci.empty.v1+json",
						"size": 2
					},
					"layers": [
						{
							"digest": "sha256:d34db33f",
							"mediaType": "application/test",
							"size": %d
						}
					]
				}`, tc.declaredSize)
				layerReader := &countingReader{r: bytes.NewReader(tc.content)}
				var fetched bool
				p := &Puller{
					newRepository: newMockRepositoryFactory(&registryRepositoryMock{
						fetch: func(_ context.Context, _ ocispec.Descriptor) (io.ReadCloser, error) {
							fetched = true
							return io.NopCloser(layerReader), nil
						},
						fetchReference: func(
							_ context.Context,
							_ string,
						) (ocispec.Descriptor, io.ReadCloser, error) {
							return ocispec.Descriptor{
								Digest:    digest.Digest("sha256:cafebabe"),
								MediaType: ocispec.MediaTypeImageManifest,
							}, io.NopCloser(bytes.NewReader(manifest)), nil
						},
					}),
				}

				_, _, err := p.PullLayer(ctx, "registry.io/ns/repo:1.0.0", "application/test", "", "", testMaxLayerSize)
				require.ErrorIs(t, err, limits.ErrContentTooLarge)
				assert.Equal(t, tc.fetched, fetched)
				assert.LessOrEqual(t, layerReader.n, int64(testMaxLayerSize+1))
			})
		}
	})

	t.Run("does not read index children larger than the limit", func(t *testing.T) {
		t.Parallel()

		index := fmt.Appendf(nil, `{
			"schemaVersion": 2,
			"mediaType": "application/vnd.oci.image.index.v1+json",
			"manifests": [
				{
					"digest": "sha256:d34db33f",
					"mediaType": "application/vnd.oci.image.manifest.v1+json",
					"size": %d
				}
			]
		}`, maxManifestSize+1)
		var fetched bool
		p := &Puller{
			newRepository: newMockRepositoryFactory(&registryRepositoryMock{
				fetch: func(_ context.Context, _ ocispec.Descriptor) (io.ReadCloser, error) {
					fetched = true
					return nil, assert.AnError
				},
				fetchReference: func(
					_ context.Context,
					_ string,
				) (ocispec.Descriptor, io.ReadCloser, error) {
					return ocispec.Descriptor{
						Digest:    digest.Digest("sha256:index"),
						MediaType: ocispec.MediaTypeImageIndex,
					}, io.NopCloser(bytes.NewReader(index)), nil
				},
			}),
		}

		_, _, err := p.PullLayer(ctx, "registry.io/ns/repo:1.0.0", "application/test", "", "", testMaxLayerSize)
		require.ErrorIs(t, err, limits.ErrContentTooLarge)
		assert.Contains(t, err.Error(), "error reading manifest")
		assert.False(t, fetched)
	})

	t.Run("limits how much of the artifact is walked", func(t *testing.T) {
		t.Parallel()

		// newIndex returns an index with the number of children provided,
		// whose digests are built using the prefix given
		newIndex := func(prefix string, children int, mediaType string) []byte {
			manifests := make([]ocispec.Descriptor, 0, children)
			for i := range children {
				manifests = append(manifests, ocispec.Descriptor{
					Digest:    digest.Digest(fmt.Sprintf("sha256:%s%d", prefix, i)),
					MediaType: mediaType,
					Size:      4,
				})
			}
			data, err := json.Marshal(ocispec.Index{
				MediaType: ocispec.MediaTypeImageIndex,
				Manifests: manifests,
			})
			require.NoError(t, err)
			return data
		}
		manifestWithoutLayer := []byte(`{"schemaVersion": 2, "layers": []}`)
		manifestWithTooManyLayers, err := json.Marshal(ocispec.Manifest{
			Layers: make([]ocispec.Descriptor, maxManifestEntries+1),
		})
		require.NoError(t, err)

		testCases := []struct {
			name            string
			root            []byte
			rootMediaType   string
			fetch           func(fetched int, target ocispec.Descriptor) []byte
			expectedErr     string
			expectedFetches int
		}{
			{
				name:          "indexes nested too deep",
				root:          newIndex("level0-", 1, ocispec.MediaTypeImageIndex),
				rootMediaType: ocispec.MediaTypeImageIndex,
				fetch: func(fetched int, _ ocispec.Descriptor) []byte {
					return newIndex(fmt.Sprintf("level%d-", fetched), 1, ocispec.MediaTypeImageIndex)
				},
				expectedErr:     "too many nested indexes",
				expectedFetches: maxIndexDepth,
			},
			{
				name:          "too many manifests in an index",
				root:          newIndex("child", maxManifestEntries+1, ocispec.MediaTypeImageManifest),
				rootMediaType: ocispec.MediaTypeImageIndex,
				fetch: func(int, ocispec.Descriptor) []byte {
					return manifestWithoutLayer
				},
				expectedErr:     "too many entries in a manifest or index",
				expectedFetches: 0,
			},
			{
				name:          "too many manifests fetched",
				root:          newIndex("child", maxManifestsFetched+1, ocispec.MediaTypeImageManifest),
				rootMediaType: ocispec.MediaTypeImageIndex,
				fetch: func(int, ocispec.Descriptor) []byte {
					return manifestWithoutLayer
				},
				expectedErr:     "too many manifests",
				expectedFetches: maxManifestsFetched,
			},
			{
				name:          "too many layers in a manifest",
				root:          manifestWithTooManyLayers,
				rootMediaType: ocispec.MediaTypeImageManifest,
				fetch: func(int, ocispec.Descriptor) []byte {
					return nil
				},
				expectedErr:     "too many entries in a manifest or index",
				expectedFetches: 0,
			},
		}
		for _, tc := range testCases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				var fetched int
				p := &Puller{
					newRepository: newMockRepositoryFactory(&registryRepositoryMock{
						fetch: func(_ context.Context, target ocispec.Descriptor) (io.ReadCloser, error) {
							fetched++
							return io.NopCloser(bytes.NewReader(tc.fetch(fetched, target))), nil
						},
						fetchReference: func(
							_ context.Context,
							_ string,
						) (ocispec.Descriptor, io.ReadCloser, error) {
							return ocispec.Descriptor{
								Digest:    digest.Digest("sha256:root"),
								MediaType: tc.rootMediaType,
							}, io.NopCloser(bytes.NewReader(tc.root)), nil
						},
					}),
				}

				_, _, err := p.PullLayer(ctx, "registry.io/ns/repo:1.0.0", "application/test", "", "", testMaxLayerSize)
				require.ErrorIs(t, err, ErrArtifactTooComplex)
				assert.Contains(t, err.Error(), tc.expectedErr)
				assert.Equal(t, tc.expectedFetches, fetched)
			})
		}
	})

	t.Run("walks artifacts that are within the limits", func(t *testing.T) {
		t.Parallel()

		const layerDigest = digest.Digest("sha256:layer")
		newDocument := func(v any) []byte {
			data, err := json.Marshal(v)
			require.NoError(t, err)
			return data
		}
		newIndex := func(children ...digest.Digest) []byte {
			manifests := make([]ocispec.Descriptor, 0, len(children))
			for _, child := range children {
				manifests = append(manifests, ocispec.Descriptor{Digest: child, Size: 4})
			}
			return newDocument(ocispec.Index{MediaType: ocispec.MediaTypeImageIndex, Manifests: manifests})
		}
		manifestWithLayer := newDocument(ocispec.Manifest{Layers: []ocispec.Descriptor{
			{Digest: layerDigest, MediaType: "application/test", Size: 4},
		}})
		manifestWithoutLayer := newDocument(ocispec.Manifest{})

		// A manifest with as many layers as allowed, the last one being the
		// one requested
		layers := make([]ocispec.Descriptor, maxManifestEntries)
		layers[maxManifestEntries-1] = ocispec.Descriptor{Digest: layerDigest, MediaType: "application/test", Size: 4}
		manifestWithMaxLayers := newDocument(ocispec.Manifest{Layers: layers})

		// An index with as many manifests as can be fetched, the last one
		// being the one that contains the layer requested
		children := make([]digest.Digest, 0, maxManifestsFetched)
		wideIndexDocuments := make(map[digest.Digest][]byte)
		for i := range maxManifestsFetched {
			child := digest.Digest(fmt.Sprintf("sha256:child%d", i))
			children = append(children, child)
			wideIndexDocuments[child] = manifestWithoutLayer
		}
		wideIndexDocuments[children[maxManifestsFetched-1]] = manifestWithLayer

		testCases := []struct {
			name      string
			root      []byte
			documents map[digest.Digest][]byte
		}{
			{
				name: "as many levels of indexes as allowed",
				root: newIndex("sha256:level1"),
				documents: map[digest.Digest][]byte{
					"sha256:level1":   newIndex("sha256:level2"),
					"sha256:level2":   newIndex("sha256:manifest"),
					"sha256:manifest": manifestWithLayer,
				},
			},
			{
				name: "as many layers in a manifest as allowed",
				root: manifestWithMaxLayers,
			},
			{
				name:      "as many manifests fetched as allowed",
				root:      newIndex(children...),
				documents: wideIndexDocuments,
			},
		}
		for _, tc := range testCases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				p := &Puller{
					newRepository: newMockRepositoryFactory(&registryRepositoryMock{
						fetch: func(_ context.Context, target ocispec.Descriptor) (io.ReadCloser, error) {
							if target.Digest == layerDigest {
								return io.NopCloser(bytes.NewReader([]byte("data"))), nil
							}
							document, ok := tc.documents[target.Digest]
							if !ok {
								return nil, assert.AnError
							}
							return io.NopCloser(bytes.NewReader(document)), nil
						},
						fetchReference: func(
							_ context.Context,
							_ string,
						) (ocispec.Descriptor, io.ReadCloser, error) {
							return ocispec.Descriptor{Digest: "sha256:root"}, io.NopCloser(bytes.NewReader(tc.root)), nil
						},
					}),
				}

				desc, data, err := p.PullLayer(ctx, "registry.io/ns/repo:1.0.0", "application/test", "", "", testMaxLayerSize)
				require.NoError(t, err)
				assert.Equal(t, layerDigest, desc.Digest)
				assert.Equal(t, []byte("data"), data)
			})
		}
	})

	t.Run("does not fetch the same manifest twice", func(t *testing.T) {
		t.Parallel()

		index := []byte(`{
			"schemaVersion": 2,
			"mediaType": "application/vnd.oci.image.index.v1+json",
			"manifests": [
				{
					"digest": "sha256:d34db33f",
					"mediaType": "application/vnd.oci.image.manifest.v1+json",
					"size": 4
				},
				{
					"digest": "sha256:d34db33f",
					"mediaType": "application/vnd.oci.image.manifest.v1+json",
					"size": 4
				}
			]
		}`)
		var fetched int
		p := &Puller{
			newRepository: newMockRepositoryFactory(&registryRepositoryMock{
				fetch: func(_ context.Context, _ ocispec.Descriptor) (io.ReadCloser, error) {
					fetched++
					return io.NopCloser(bytes.NewReader([]byte(`{"schemaVersion": 2, "layers": []}`))), nil
				},
				fetchReference: func(
					_ context.Context,
					_ string,
				) (ocispec.Descriptor, io.ReadCloser, error) {
					return ocispec.Descriptor{
						Digest:    digest.Digest("sha256:index"),
						MediaType: ocispec.MediaTypeImageIndex,
					}, io.NopCloser(bytes.NewReader(index)), nil
				},
			}),
		}

		_, _, err := p.PullLayer(ctx, "registry.io/ns/repo:1.0.0", "application/test", "", "", testMaxLayerSize)
		require.ErrorIs(t, err, ErrLayerNotFound)
		assert.Equal(t, 1, fetched)
	})

	t.Run("pulls layers as large as the limit", func(t *testing.T) {
		t.Parallel()

		content := make([]byte, testMaxLayerSize)
		manifest := fmt.Appendf(nil, `{
			"schemaVersion": 2,
			"config": {
				"digest": "sha256:c0ffee",
				"mediaType": "application/vnd.oci.empty.v1+json",
				"size": 2
			},
			"layers": [
				{
					"digest": "sha256:d34db33f",
					"mediaType": "application/test",
					"size": %d
				}
			]
		}`, len(content))
		p := &Puller{
			newRepository: newMockRepositoryFactory(&registryRepositoryMock{
				fetch: func(_ context.Context, _ ocispec.Descriptor) (io.ReadCloser, error) {
					return io.NopCloser(bytes.NewReader(content)), nil
				},
				fetchReference: func(
					_ context.Context,
					_ string,
				) (ocispec.Descriptor, io.ReadCloser, error) {
					return ocispec.Descriptor{
						Digest:    digest.Digest("sha256:cafebabe"),
						MediaType: ocispec.MediaTypeImageManifest,
					}, io.NopCloser(bytes.NewReader(manifest)), nil
				},
			}),
		}

		_, data, err := p.PullLayer(ctx, "registry.io/ns/repo:1.0.0", "application/test", "", "", testMaxLayerSize)
		require.NoError(t, err)
		assert.Equal(t, content, data)
	})
}

// countingReader is a reader that keeps track of the number of bytes read
// from the underlying reader.
type countingReader struct {
	r io.Reader
	n int64
}

// Read implements the io.Reader interface.
func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// TestDescriptorsDecoding verifies that lists of descriptors are limited while
// they are decoded. It is not run in parallel as it measures memory allocated.
func TestDescriptorsDecoding(t *testing.T) {
	newList := func(entries int) []byte {
		return []byte("[" + strings.TrimSuffix(strings.Repeat("{},", entries), ",") + "]")
	}

	t.Run("list within the limit", func(t *testing.T) {
		for _, data := range [][]byte{
			[]byte("null"),
			newList(0),
			newList(maxManifestEntries),
		} {
			var list descriptors
			require.NoError(t, json.Unmarshal(data, &list))
			assert.Len(t, list, bytes.Count(data, []byte("{}")))
		}
	})

	t.Run("invalid list", func(t *testing.T) {
		for _, data := range []string{`"text"`, `{}`, `[1]`} {
			var list descriptors
			err := json.Unmarshal([]byte(data), &list)
			require.Error(t, err)
			assert.NotErrorIs(t, err, ErrArtifactTooComplex)
		}
	})

	t.Run("list over the limit", func(t *testing.T) {
		var list descriptors
		err := json.Unmarshal(newList(maxManifestEntries+1), &list)
		require.ErrorIs(t, err, ErrArtifactTooComplex)
		assert.Empty(t, list)
	})

	t.Run("documents full of entries are not decoded", func(t *testing.T) {
		// A document as large as allowed with as many entries as it can hold,
		// which would take many times its size if they were all decoded
		entries := newList((maxManifestSize - 64) / len("{},"))
		documents := map[string][]byte{
			"index":    append(append([]byte(`{"manifests":`), entries...), '}'),
			"manifest": append(append([]byte(`{"layers":`), entries...), '}'),
		}
		for name, document := range documents {
			require.LessOrEqual(t, len(document), maxManifestSize)

			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			var err error
			if name == "index" {
				_, _, err = indexFromDescriptor(ocispec.Descriptor{}, document)
			} else {
				_, err = unmarshalManifest(document)
			}
			runtime.ReadMemStats(&after)

			require.ErrorIs(t, err, ErrArtifactTooComplex, name)
			assert.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(2*maxManifestSize), name)
		}
	})
}
