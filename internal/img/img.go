package img

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"net/http"
	"net/url"
	"strings"

	"github.com/artifacthub/hub/internal/httpw"
	"github.com/artifacthub/hub/internal/limits"
	"github.com/disintegration/imaging"
	"github.com/vincent-petithory/dataurl"
)

const (
	// MaxSize is the maximum size allowed for an image, in bytes.
	MaxSize = 2 << 20

	// MaxPixels is the maximum number of pixels allowed in an image, as the
	// memory needed to decode it depends on them and not on its size in bytes.
	// Depending on the format, decoding an image can take around 20 bytes per
	// pixel (e.g. progressive JPEG).
	MaxPixels = 16 << 20

	// MaxSideLength is the maximum width or height allowed for an image, in
	// pixels, as the memory needed to resize it depends on its longest side.
	MaxSideLength = 16384

	// maxConcurrentDecodes is the maximum number of images decoded and resized
	// at the same time, as each of them can take a few hundred MiB of memory.
	maxConcurrentDecodes = 2
)

var (
	// ErrTooLarge indicates that an image exceeds the limits allowed.
	ErrTooLarge = fmt.Errorf(
		"image too large (limits: %d MiB, %d megapixels, %d pixels per side)",
		MaxSize>>20, MaxPixels>>20, MaxSideLength,
	)

	// errInvalidDimensions indicates that the dimensions of an image are not
	// valid.
	errInvalidDimensions = errors.New("invalid image dimensions")

	// decodeSlots limits the number of images decoded and resized at the same
	// time to maxConcurrentDecodes.
	decodeSlots = make(chan struct{}, maxConcurrentDecodes)
)

// HTTPClient defines the methods an HTTPClient implementation must provide.
type HTTPClient interface {
	Do(req *http.Request) (*http.Response, error)
}

// Store describes the methods an image.Store implementation must provide.
type Store interface {
	// DownloadAndSaveImage downloads the image located at the url provided and
	// stores it returning the image ID.
	DownloadAndSaveImage(ctx context.Context, imageURL string) (imageID string, err error)

	// GetImage returns the image identified by the ID and version provided.
	GetImage(ctx context.Context, imageID, version string) (datd []byte, err error)

	// SaveImage stores an image returning the image ID.
	SaveImage(ctx context.Context, data []byte) (imageID string, err error)
}

// Version represents a specific size version of an image.
type Version struct {
	Version string
	Data    []byte
}

// Download downloads the image located at the url provided. If it's a data url
// the image is extracted from it. Otherwise it's downloaded using the url.
// Images larger than MaxSize are not accepted.
func Download(
	ctx context.Context,
	hc HTTPClient,
	imageURL string,
) ([]byte, error) {
	// Image in data url
	if strings.HasPrefix(imageURL, "data:") {
		dataURL, err := dataurl.DecodeString(imageURL)
		if err != nil {
			return nil, err
		}
		if len(dataURL.Data) > MaxSize {
			return nil, ErrTooLarge
		}
		return dataURL.Data, nil
	}

	// Download image using url provided
	req, err := httpw.NewRequest("GET", imageURL, nil)
	if err != nil {
		return nil, err
	}
	if _, err := url.Parse(imageURL); err != nil {
		return nil, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected status code received: %d", resp.StatusCode)
	}
	data, err := limits.ReadBody(resp, MaxSize)
	if errors.Is(err, limits.ErrContentTooLarge) {
		return nil, ErrTooLarge
	}
	return data, err
}

// GenerateVersions generates multiple versions of different sizes for the
// image provided, which cannot have more than MaxPixels pixels or a side longer
// than MaxSideLength.
func GenerateVersions(data []byte) ([]*Version, error) {
	// Define versions spec
	spec := []struct {
		version string
		width   int
		height  int
	}{
		{"1x", 80, 80},
		{"2x", 160, 160},
		{"3x", 240, 240},
		{"4x", 320, 320},
	}

	// Check the dimensions of the image before decoding it, as the memory
	// used to decode and resize it depends on them
	if err := checkDimensions(data); err != nil {
		return nil, err
	}

	// Wait for a slot, as decoding and resizing images is memory intensive
	decodeSlots <- struct{}{}
	defer func() { <-decodeSlots }()

	// Decode original image data
	img, err := imaging.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}

	// Generate image versions
	imgVersions := make([]*Version, 0, len(spec))
	for _, e := range spec {
		imgVersion := imaging.Fit(img, e.width, e.height, imaging.Lanczos)
		var buf bytes.Buffer
		if err := imaging.Encode(&buf, imgVersion, imaging.PNG); err != nil {
			return nil, err
		}
		imgVersions = append(imgVersions, &Version{
			Version: e.version,
			Data:    buf.Bytes(),
		})
	}

	return imgVersions, nil
}

// checkDimensions checks that the dimensions of the image provided are valid
// and do not exceed the limits allowed, without decoding it.
func checkDimensions(data []byte) error {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return err
	}
	switch {
	case cfg.Width <= 0 || cfg.Height <= 0:
		return errInvalidDimensions
	case cfg.Width > MaxSideLength || cfg.Height > MaxSideLength:
		return ErrTooLarge
	case int64(cfg.Width)*int64(cfg.Height) > MaxPixels:
		return ErrTooLarge
	}
	return nil
}
