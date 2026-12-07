// Package limits provides some helpers to limit the size of the content
// obtained from sources that are not trusted, like remote servers.
package limits

import (
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"

	"github.com/spf13/viper"
)

// ErrContentTooLarge indicates that some content is larger than the limit
// allowed for it.
var ErrContentTooLarge = errors.New("content too large")

// ReadAll reads from the reader provided until EOF, like io.ReadAll, failing
// with ErrContentTooLarge when there is more content than the limit provided.
// It is meant to read content whose size is decided by someone else, like the
// body of a response received from a remote server, so that it cannot use an
// arbitrary amount of memory.
func ReadAll(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(NewReader(r, limit))
	if err != nil {
		return nil, err
	}
	return data, nil
}

// NewReader returns a reader that reads from the reader provided, failing with
// ErrContentTooLarge when there is more content than the limit provided. No
// more than one byte over the limit is read from the underlying reader. A
// negative limit is the same as no content being allowed.
func NewReader(r io.Reader, limit int64) io.Reader {
	limit = max(limit, 0)
	return &reader{r: r, limit: limit, remaining: limit}
}

// NewReadCloser returns a reader that reads from the one provided as the reader
// returned by NewReader does, and closes it when closed. It can be used to
// limit the body of a response.
//
// The reader provided is also closed as soon as the limit is exceeded, as
// there is nothing else to read from it. Callers are still expected to close
// the reader returned, but some stop caring about a body once reading it has
// failed, which would otherwise leave its connection open.
func NewReadCloser(rc io.ReadCloser, limit int64) io.ReadCloser {
	return &readCloser{r: NewReader(rc, limit), c: rc}
}

// readCloser is the io.ReadCloser implementation returned by NewReadCloser.
type readCloser struct {
	r      io.Reader
	c      io.Closer
	closed bool
}

// Read implements the io.Reader interface.
func (rc *readCloser) Read(p []byte) (int, error) {
	n, err := rc.r.Read(p)
	if errors.Is(err, ErrContentTooLarge) {
		_ = rc.Close()
	}
	return n, err
}

// Close implements the io.Closer interface.
func (rc *readCloser) Close() error {
	if rc.closed {
		return nil
	}
	rc.closed = true
	return rc.c.Close()
}

// reader is the io.Reader implementation returned by NewReader.
type reader struct {
	r         io.Reader
	limit     int64
	remaining int64
}

// Read implements the io.Reader interface.
func (r *reader) Read(p []byte) (int, error) {
	// Content over the largest limit cannot (and does not need to) be detected
	if r.limit == math.MaxInt64 {
		return r.r.Read(p)
	}
	if r.remaining < 0 {
		return 0, ContentTooLargeError(r.limit)
	}

	// One more byte than allowed is read to detect content over the limit
	allowed := r.remaining
	if int64(len(p)) > allowed+1 {
		p = p[:allowed+1]
	}
	n, err := r.r.Read(p)
	r.remaining -= int64(n)
	if r.remaining < 0 {
		return int(allowed), ContentTooLargeError(r.limit)
	}
	return n, err
}

// ReadBody reads the body of the response provided using ReadAll. When the
// response declares a length over the limit, it fails without reading it.
func ReadBody(resp *http.Response, limit int64) ([]byte, error) {
	if resp.ContentLength > limit {
		return nil, ContentTooLargeError(limit)
	}
	return ReadAll(resp.Body, limit)
}

// ContentTooLargeError returns an ErrContentTooLarge error that includes the
// limit that was exceeded.
func ContentTooLargeError(limit int64) error {
	return fmt.Errorf("%w (limit: %d bytes)", ErrContentTooLarge, limit)
}

// Get returns the limit set in the configuration for the key provided, or the
// default one when it has not been set to a positive value.
func Get(cfg *viper.Viper, key string, defaultLimit int64) int64 {
	if cfg == nil {
		return defaultLimit
	}
	return OrDefault(cfg.GetInt64(key), defaultLimit)
}

// OrDefault returns the limit provided, or the default one when it is not a
// positive value.
func OrDefault(limit, defaultLimit int64) int64 {
	if limit > 0 {
		return limit
	}
	return defaultLimit
}

// Near checks if the size provided is over half of the limit provided, which
// is when content that is still accepted is worth a warning.
func Near(size int, limit int64) bool {
	return int64(size) > limit/2
}
