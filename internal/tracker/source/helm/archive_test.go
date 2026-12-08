package helm

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/artifacthub/hub/internal/limits"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"helm.sh/helm/v3/pkg/chart/loader"
)

// tarBlockSize is the size of the blocks tar archives are made of: the header
// of an entry takes one, its content is padded to fill the last one it uses,
// and two empty ones mark the end of the archive.
const tarBlockSize = 512

// archiveEntry represents an entry of an archive created with newArchive.
type archiveEntry struct {
	name    string
	content []byte
}

// newArchive returns a gzipped tar archive with the entries provided.
func newArchive(t *testing.T, entries ...archiveEntry) []byte {
	t.Helper()

	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, e := range entries {
		require.NoError(t, tw.WriteHeader(&tar.Header{
			Name: e.name,
			Mode: 0o600,
			Size: int64(len(e.content)),
		}))
		_, err := tw.Write(e.content)
		require.NoError(t, err)
	}
	require.NoError(t, tw.Close())
	require.NoError(t, zw.Close())
	return buf.Bytes()
}

// newSparseArchive returns a gzipped tar archive with a single sparse file of
// the size provided that has no data: all its content is a hole, which takes
// no space in the archive. The archive/tar package cannot write sparse files,
// so the header of the entry (in the old GNU format) is built by hand.
func newSparseArchive(t *testing.T, name string, size int64) []byte {
	t.Helper()

	header := make([]byte, tarBlockSize)
	field := func(offset int, value string) { copy(header[offset:], value) }
	octal := func(offset int, value int64) { field(offset, fmt.Sprintf("%011o\x00", value)) }
	field(0, name)
	field(100, "0000600\x00") // Mode
	field(108, "0000000\x00") // Owner
	field(116, "0000000\x00") // Group
	octal(124, 0)             // Size of the data stored in the archive
	octal(136, 0)             // Modification time
	header[156] = 'S'         // Type: sparse file
	field(257, "ustar  \x00") // GNU format
	octal(386, size)          // Sparse map: a single fragment with no data
	octal(398, 0)             // located at the end of the file
	octal(483, size)          // Real size of the file
	field(148, "        ")    // The checksum is computed with its field blank
	var checksum int64
	for _, b := range header {
		checksum += int64(b)
	}
	field(148, fmt.Sprintf("%06o\x00 ", checksum))

	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, err := zw.Write(header)
	require.NoError(t, err)
	_, err = zw.Write(make([]byte, 2*tarBlockSize))
	require.NoError(t, err)
	require.NoError(t, zw.Close())
	return buf.Bytes()
}

func TestCheckChartSize(t *testing.T) {
	t.Parallel()

	const maxSize = 64 << 10
	kb := func(n int) []byte { return make([]byte, n<<10) }

	testCases := []struct {
		name     string
		archive  func(t *testing.T) []byte
		tooLarge bool
	}{
		{
			name: "content within the limit",
			archive: func(t *testing.T) []byte {
				return newArchive(t,
					archiveEntry{"chart/Chart.yaml", kb(1)},
					archiveEntry{"chart/values.yaml", kb(40)},
				)
			},
		},
		{
			// The header of the entry and the end of the archive count too
			name: "archive as large as the limit",
			archive: func(t *testing.T) []byte {
				return newArchive(t, archiveEntry{"chart/values.yaml", make([]byte, maxSize-3*tarBlockSize)})
			},
		},
		{
			name: "archive larger than the limit",
			archive: func(t *testing.T) []byte {
				return newArchive(t, archiveEntry{"chart/values.yaml", make([]byte, maxSize-3*tarBlockSize+1)})
			},
			tooLarge: true,
		},
		{
			name: "content of several files larger than the limit",
			archive: func(t *testing.T) []byte {
				return newArchive(t,
					archiveEntry{"chart/values.yaml", kb(40)},
					archiveEntry{"chart/README.md", kb(40)},
				)
			},
			tooLarge: true,
		},
		{
			name: "too many empty entries",
			archive: func(t *testing.T) []byte {
				entries := make([]archiveEntry, maxSize/tarBlockSize+1)
				for i := range entries {
					entries[i].name = "chart/templates/empty"
				}
				return newArchive(t, entries...)
			},
			tooLarge: true,
		},
		{
			name: "packaged charts within the limit",
			archive: func(t *testing.T) []byte {
				subchart := newArchive(t, archiveEntry{"subchart/values.yaml", kb(20)})
				return newArchive(t,
					archiveEntry{"chart/values.yaml", kb(20)},
					archiveEntry{"chart/charts/subchart-1.0.0.tgz", subchart},
				)
			},
		},
		{
			name: "packaged charts make the content larger than the limit",
			archive: func(t *testing.T) []byte {
				// Each archive is well within the limit on its own
				subchart := newArchive(t, archiveEntry{"subchart/values.yaml", kb(30)})
				return newArchive(t,
					archiveEntry{"chart/charts/subchart1-1.0.0.tgz", subchart},
					archiveEntry{"chart/charts/subchart2-1.0.0.tgz", subchart},
					archiveEntry{"chart/charts/subchart3-1.0.0.tgz", subchart},
				)
			},
			tooLarge: true,
		},
		{
			name: "charts packaged at any depth are considered",
			archive: func(t *testing.T) []byte {
				archive := newArchive(t, archiveEntry{"chart/values.yaml", kb(30)})
				for range 5 {
					archive = newArchive(t,
						archiveEntry{"chart/values.yaml", kb(10)},
						archiveEntry{"chart/charts/chart-1.0.0.tgz", archive},
					)
				}
				return archive
			},
			tooLarge: true,
		},
		{
			name: "charts packaged in an unpacked subchart are considered",
			archive: func(t *testing.T) []byte {
				subchart := newArchive(t, archiveEntry{"subchart/values.yaml", kb(60)})
				return newArchive(t,
					archiveEntry{"chart/values.yaml", kb(10)},
					archiveEntry{"chart/charts/unpacked/charts/subchart-1.0.0.tgz", subchart},
				)
			},
			tooLarge: true,
		},
		{
			// Helm cleans the names of the entries before using them
			name: "packaged charts using names that are not clean are considered",
			archive: func(t *testing.T) []byte {
				subchart := newArchive(t, archiveEntry{"subchart/values.yaml", kb(15)})
				return newArchive(t,
					archiveEntry{"chart/values.yaml", kb(10)},
					archiveEntry{"chart/charts/./subchart1-1.0.0.tgz", subchart},
					archiveEntry{"chart/charts//subchart2-1.0.0.tgz", subchart},
					archiveEntry{"chart/charts/other/../subchart3-1.0.0.tgz", subchart},
					archiveEntry{"chart/other/../charts/subchart4-1.0.0.tgz", subchart},
				)
			},
			tooLarge: true,
		},
		{
			// Helm removes the byte order mark from the beginning of files
			name: "packaged charts starting with a byte order mark are considered",
			archive: func(t *testing.T) []byte {
				subchart := newArchive(t, archiveEntry{"subchart/values.yaml", kb(60)})
				return newArchive(t,
					archiveEntry{"chart/values.yaml", kb(10)},
					archiveEntry{"chart/charts/subchart-1.0.0.tgz", append([]byte("\xEF\xBB\xBF"), subchart...)},
				)
			},
			tooLarge: true,
		},
		{
			// Names can be long, and they are kept in memory as well
			name: "entries with long names",
			archive: func(t *testing.T) []byte {
				entries := make([]archiveEntry, 0, 8)
				for i := range 8 {
					entries = append(entries, archiveEntry{name: fmt.Sprintf("chart/%d/%s", i, strings.Repeat("a", 10<<10))})
				}
				return newArchive(t, entries...)
			},
			tooLarge: true,
		},
		{
			name: "packaged charts using windows paths are considered",
			archive: func(t *testing.T) []byte {
				subchart := newArchive(t, archiveEntry{"subchart/values.yaml", kb(60)})
				return newArchive(t,
					archiveEntry{`chart\values.yaml`, kb(10)},
					archiveEntry{`chart\charts\subchart-1.0.0.tgz`, subchart},
				)
			},
			tooLarge: true,
		},
		{
			// The content of a sparse file takes much more than the data it
			// is read from
			name: "sparse file within the limit",
			archive: func(t *testing.T) []byte {
				return newSparseArchive(t, "chart/values.yaml", maxSize/2)
			},
		},
		{
			name: "sparse file larger than the limit",
			archive: func(t *testing.T) []byte {
				return newSparseArchive(t, "chart/values.yaml", maxSize+1)
			},
			tooLarge: true,
		},
		{
			name: "other archives are not read",
			archive: func(t *testing.T) []byte {
				other := newArchive(t, archiveEntry{"data", kb(60)})
				return newArchive(t,
					archiveEntry{"chart/values.yaml", kb(10)},
					archiveEntry{"chart/files/data.tgz", other},
				)
			},
		},
		{
			name: "invalid archive",
			archive: func(*testing.T) []byte {
				return []byte("not an archive")
			},
		},
		{
			name: "invalid packaged chart",
			archive: func(t *testing.T) []byte {
				return newArchive(t,
					archiveEntry{"chart/values.yaml", kb(10)},
					archiveEntry{"chart/charts/subchart-1.0.0.tgz", []byte("not an archive")},
				)
			},
		},
		{
			name: "truncated archive",
			archive: func(t *testing.T) []byte {
				archive := newArchive(t, archiveEntry{"chart/values.yaml", bytes.Repeat([]byte("data"), 1024)})
				return archive[:len(archive)/2]
			},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := checkChartSize(tc.archive(t), maxSize)
			if tc.tooLarge {
				require.ErrorIs(t, err, limits.ErrContentTooLarge)
			} else {
				require.NoError(t, err)
			}
		})
	}

	t.Run("archives are not read past an entry Helm does not accept", func(t *testing.T) {
		t.Parallel()

		// Helm does not load archives with entries this large, so what
		// follows does not need to be checked
		subchart := newArchive(t, archiveEntry{"subchart/values.yaml", kb(60)})
		archive := newArchive(t,
			archiveEntry{"chart/Chart.yaml", []byte("apiVersion: v2\nname: chart\nversion: 1.0.0\n")},
			archiveEntry{"chart/files/large", make([]byte, loader.MaxDecompressedFileSize+1)},
			archiveEntry{"chart/charts/subchart1-1.0.0.tgz", subchart},
			archiveEntry{"chart/charts/subchart2-1.0.0.tgz", subchart},
		)

		require.NoError(t, checkChartSize(archive, loader.MaxDecompressedFileSize+maxSize))
		_, err := loader.LoadArchive(bytes.NewReader(archive))
		require.Error(t, err)
	})

	t.Run("sparse files are read as the size they declare", func(t *testing.T) {
		t.Parallel()

		// Makes sure the archives used to test sparse files are valid
		zr, err := gzip.NewReader(bytes.NewReader(newSparseArchive(t, "chart/values.yaml", maxSize)))
		require.NoError(t, err)
		tr := tar.NewReader(zr)
		hd, err := tr.Next()
		require.NoError(t, err)
		assert.Equal(t, "chart/values.yaml", hd.Name)
		assert.Equal(t, int64(maxSize), hd.Size)
		n, err := io.Copy(io.Discard, tr) // #nosec G110 -- small archive built by the test
		require.NoError(t, err)
		assert.Equal(t, int64(maxSize), n)
	})

	t.Run("real chart with the limit used to load charts", func(t *testing.T) {
		t.Parallel()

		archive, err := os.ReadFile("testdata/pkg1-1.0.0.tgz")
		require.NoError(t, err)
		assert.NoError(t, checkChartSize(archive, maxChartSize))
	})
}
