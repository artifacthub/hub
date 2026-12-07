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
	// One more byte than allowed is read to detect content over the limit,
	// which is not possible (or needed) with the largest limit
	if limit < math.MaxInt64 {
		r = io.LimitReader(r, limit+1)
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, ContentTooLargeError(limit)
	}
	return data, nil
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
