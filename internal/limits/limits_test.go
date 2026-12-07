package limits

import (
	"bytes"
	"errors"
	"io"
	"math"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadAll(t *testing.T) {
	t.Parallel()

	t.Run("content within the limit", func(t *testing.T) {
		t.Parallel()

		testCases := []struct {
			name    string
			content []byte
		}{
			{"empty", []byte{}},
			{"smaller than the limit", []byte("data")},
			{"as large as the limit", bytes.Repeat([]byte("a"), 10)},
		}
		for _, tc := range testCases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				data, err := ReadAll(bytes.NewReader(tc.content), 10)
				require.NoError(t, err)
				assert.Equal(t, tc.content, data)
			})
		}
	})

	t.Run("content larger than the limit", func(t *testing.T) {
		t.Parallel()

		r := bytes.NewReader(bytes.Repeat([]byte("a"), 100))
		data, err := ReadAll(r, 10)
		require.ErrorIs(t, err, ErrContentTooLarge)
		assert.Contains(t, err.Error(), "limit: 10 bytes")
		assert.Nil(t, data)
		assert.Equal(t, 89, r.Len(), "no more than one byte over the limit should be read")
	})

	t.Run("largest limit", func(t *testing.T) {
		t.Parallel()

		data, err := ReadAll(bytes.NewReader([]byte("data")), math.MaxInt64)
		require.NoError(t, err)
		assert.Equal(t, []byte("data"), data)
	})

	t.Run("error reading content", func(t *testing.T) {
		t.Parallel()

		errRead := errors.New("read error")
		data, err := ReadAll(io.MultiReader(bytes.NewReader([]byte("data")), errReader{errRead}), 10)
		require.ErrorIs(t, err, errRead)
		assert.Nil(t, data)
	})
}

func TestNewReader(t *testing.T) {
	t.Parallel()

	t.Run("content within the limit", func(t *testing.T) {
		t.Parallel()

		for _, content := range []string{"", "data", "0123456789"} {
			// Read in small chunks, to go through several reads
			data, err := io.ReadAll(iotest.OneByteReader(NewReader(strings.NewReader(content), 10)))
			require.NoError(t, err)
			assert.Equal(t, content, string(data))
		}
	})

	t.Run("content larger than the limit", func(t *testing.T) {
		t.Parallel()

		testCases := []struct {
			name       string
			bufferSize int
		}{
			{"read at once", 100},
			{"read in chunks", 3},
			{"read byte by byte", 1},
		}
		for _, tc := range testCases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				src := strings.NewReader("0123456789abcdef")
				r := NewReader(src, 10)
				var data []byte
				var err error
				for err == nil {
					buf := make([]byte, tc.bufferSize)
					var n int
					n, err = r.Read(buf)
					data = append(data, buf[:n]...)
				}

				// Only the content within the limit is returned, and no more
				// than one byte over it is read from the source
				require.ErrorIs(t, err, ErrContentTooLarge)
				assert.Equal(t, "0123456789", string(data))
				assert.Equal(t, 5, src.Len())

				// Reading again keeps failing
				n, err := r.Read(make([]byte, 10))
				require.ErrorIs(t, err, ErrContentTooLarge)
				assert.Zero(t, n)
			})
		}
	})

	t.Run("largest limit", func(t *testing.T) {
		t.Parallel()

		data, err := io.ReadAll(NewReader(strings.NewReader("data"), math.MaxInt64))
		require.NoError(t, err)
		assert.Equal(t, "data", string(data))
	})

	t.Run("negative limit", func(t *testing.T) {
		t.Parallel()

		// The same as no content being allowed
		data, err := io.ReadAll(NewReader(strings.NewReader(""), -1))
		require.NoError(t, err)
		assert.Empty(t, data)
		_, err = io.ReadAll(NewReader(strings.NewReader("data"), -1))
		require.ErrorIs(t, err, ErrContentTooLarge)
		assert.Contains(t, err.Error(), "limit: 0 bytes")
	})
}

func TestNewReadCloser(t *testing.T) {
	t.Parallel()

	t.Run("content within the limit", func(t *testing.T) {
		t.Parallel()

		src := &closeTracker{Reader: strings.NewReader("0123456789")}
		rc := NewReadCloser(src, 10)

		data, err := io.ReadAll(rc)
		require.NoError(t, err)
		assert.Equal(t, "0123456789", string(data))
		assert.Zero(t, src.closed)
		require.NoError(t, rc.Close())
		assert.Equal(t, 1, src.closed)
	})

	t.Run("content larger than the limit", func(t *testing.T) {
		t.Parallel()

		src := &closeTracker{Reader: strings.NewReader("0123456789abcdef")}
		rc := NewReadCloser(src, 10)

		// The source is closed as soon as the limit is exceeded, and it is
		// not closed again when the reader is closed
		data, err := io.ReadAll(rc)
		require.ErrorIs(t, err, ErrContentTooLarge)
		assert.Equal(t, "0123456789", string(data))
		assert.Equal(t, 1, src.closed)
		require.NoError(t, rc.Close())
		require.NoError(t, rc.Close())
		assert.Equal(t, 1, src.closed)
	})
}

func TestReadBody(t *testing.T) {
	t.Parallel()

	t.Run("body within the limit", func(t *testing.T) {
		t.Parallel()

		testCases := []struct {
			name          string
			contentLength int64
		}{
			{"length declared", 4},
			{"length unknown", -1},
		}
		for _, tc := range testCases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				data, err := ReadBody(&http.Response{
					Body:          io.NopCloser(bytes.NewReader([]byte("data"))),
					ContentLength: tc.contentLength,
				}, 4)
				require.NoError(t, err)
				assert.Equal(t, []byte("data"), data)
			})
		}
	})

	t.Run("length declared over the limit", func(t *testing.T) {
		t.Parallel()

		body := bytes.NewReader([]byte("data"))
		data, err := ReadBody(&http.Response{
			Body:          io.NopCloser(body),
			ContentLength: 5,
		}, 4)
		require.ErrorIs(t, err, ErrContentTooLarge)
		assert.Nil(t, data)
		assert.Equal(t, 4, body.Len(), "the body should not be read")
	})

	t.Run("body over the limit with a length unknown or understated", func(t *testing.T) {
		t.Parallel()

		for _, contentLength := range []int64{-1, 0, 2} {
			data, err := ReadBody(&http.Response{
				Body:          io.NopCloser(bytes.NewReader([]byte("more data"))),
				ContentLength: contentLength,
			}, 4)
			require.ErrorIs(t, err, ErrContentTooLarge)
			assert.Nil(t, data)
		}
	})
}

func TestGet(t *testing.T) {
	t.Parallel()

	const key = "limits.test"
	const defaultLimit = int64(100)

	testCases := []struct {
		name     string
		cfg      func() *viper.Viper
		expected int64
	}{
		{
			name:     "no configuration",
			cfg:      func() *viper.Viper { return nil },
			expected: defaultLimit,
		},
		{
			name:     "limit not set",
			cfg:      viper.New,
			expected: defaultLimit,
		},
		{
			name: "limit set",
			cfg: func() *viper.Viper {
				cfg := viper.New()
				cfg.Set(key, 5)
				return cfg
			},
			expected: 5,
		},
		{
			name: "limit set to zero",
			cfg: func() *viper.Viper {
				cfg := viper.New()
				cfg.Set(key, 0)
				return cfg
			},
			expected: defaultLimit,
		},
		{
			name: "limit set to a negative value",
			cfg: func() *viper.Viper {
				cfg := viper.New()
				cfg.Set(key, -1)
				return cfg
			},
			expected: defaultLimit,
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tc.expected, Get(tc.cfg(), key, defaultLimit))
		})
	}
}

func TestNear(t *testing.T) {
	t.Parallel()

	assert.False(t, Near(0, 10))
	assert.False(t, Near(5, 10))
	assert.True(t, Near(6, 10))
	assert.True(t, Near(10, 10))
}

// errReader is a reader that always fails with the error provided.
type errReader struct {
	err error
}

// Read implements the io.Reader interface.
func (r errReader) Read([]byte) (int, error) {
	return 0, r.err
}

func TestOrDefault(t *testing.T) {
	t.Parallel()

	assert.Equal(t, int64(5), OrDefault(5, 100))
	assert.Equal(t, int64(100), OrDefault(0, 100))
	assert.Equal(t, int64(100), OrDefault(-1, 100))
}

// closeTracker is a io.ReadCloser that keeps track of how many times it has
// been closed.
type closeTracker struct {
	io.Reader
	closed int
}

// Close implements the io.Closer interface.
func (c *closeTracker) Close() error {
	c.closed++
	return nil
}
