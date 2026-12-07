package helm

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"path"
	"regexp"
	"strings"

	"github.com/artifacthub/hub/internal/limits"
	"helm.sh/helm/v3/pkg/chart/loader"
)

// maxChartSize is the maximum size allowed for the content of a chart archive
// once decompressed, including the content of the charts packaged in it at any
// depth.
const maxChartSize = 100 << 20

var (
	// packagedChartRE is a regexp used to identify the entries of a chart
	// archive that are the archive of another chart, which Helm loads as
	// well, based on their name once cleaned. It matches more entries than
	// the ones Helm would load, which only makes the check done with it
	// stricter.
	packagedChartRE = regexp.MustCompile(`(^|/)charts/[^/]+\.tgz$`)

	// utf8BOM is the byte order mark Helm removes from the beginning of the
	// files of a chart.
	utf8BOM = []byte("\xEF\xBB\xBF")
)

// checkChartSize checks that the content of the chart archive provided does not
// exceed the maximum size provided once decompressed, including the content of
// the charts packaged in it at any depth.
//
// Helm limits the decompressed size of each archive it loads, but it applies
// that limit to every packaged chart separately. A small archive made of many
// nested ones could then take an arbitrary amount of memory when loaded.
//
// Archives that cannot be read are not reported: reading them stops at the
// point where Helm, which reads them the same way, will fail to load them. For
// that to hold, entries are identified and read as Helm does.
func checkChartSize(archive []byte, maxSize int64) error {
	remaining := maxSize
	pending := [][]byte{archive}
	for len(pending) > 0 {
		packaged := scanChartArchive(pending[0], &remaining)
		if remaining < 0 {
			return fmt.Errorf("error reading chart archive content: %w", limits.ContentTooLargeError(maxSize))
		}
		pending[0] = nil // No longer needed
		pending = append(pending[1:], packaged...)
	}
	return nil
}

// scanChartArchive reads the chart archive provided, deducting the size of its
// content from the size remaining, which becomes negative when the content
// does not fit. It returns the archives of the charts packaged in it, which
// are pending to be scanned.
func scanChartArchive(archive []byte, remaining *int64) [][]byte {
	zr, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil
	}
	defer zr.Close()

	// All the data decompressed counts: not just the content of the entries,
	// but also their headers, which can be large as well
	stream := &chartArchiveStream{r: zr, remaining: remaining}
	var packaged [][]byte
	tr := tar.NewReader(stream)
	for {
		// Helm does not load archives with entries larger than this, so there
		// is nothing else to check once one is found
		hd, err := tr.Next()
		if err != nil || hd.Size > loader.MaxDecompressedFileSize {
			return packaged
		}

		// Read the entry, keeping its content when it is a packaged chart.
		// The content of sparse files can be larger than the data it is
		// decompressed from, so what is read is limited separately, and what
		// was not counted when it was decompressed is counted now
		var content bytes.Buffer
		w := io.Discard
		if isPackagedChart(hd.Name) {
			w = &content
		}
		decompressed := stream.read
		n, err := io.Copy(w, io.LimitReader(tr, max(*remaining, 0)+1))
		if extra := n - (stream.read - decompressed); extra > 0 {
			*remaining -= extra
		}
		if *remaining < 0 || err != nil {
			return packaged
		}
		if content.Len() > 0 {
			packaged = append(packaged, bytes.TrimPrefix(content.Bytes(), utf8BOM))
		}
	}
}

// isPackagedChart checks if the entry of a chart archive with the name provided
// may be the archive of another chart. Names are cleaned as Helm does before
// deciding what an entry is.
func isPackagedChart(name string) bool {
	return packagedChartRE.MatchString(path.Clean(strings.ReplaceAll(name, `\`, "/")))
}

// chartArchiveStream is a reader used to read the decompressed data of a chart
// archive, which keeps track of how much is read and deducts it from the size
// remaining. It fails once there is nothing remaining.
type chartArchiveStream struct {
	r         io.Reader
	remaining *int64
	read      int64
}

// Read implements the io.Reader interface.
func (s *chartArchiveStream) Read(p []byte) (int, error) {
	if *s.remaining < 0 {
		return 0, limits.ErrContentTooLarge
	}
	n, err := s.r.Read(p)
	s.read += int64(n)
	*s.remaining -= int64(n)
	return n, err
}
