package util

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
)

const (
	// MaxFileSize is the maximum size allowed for the files read with ReadFile.
	MaxFileSize = 10 << 20 // 10 MiB
)

var (
	// ErrFileTooLarge indicates that the file is larger than MaxFileSize.
	ErrFileTooLarge = fmt.Errorf("file too large (limit: %d bytes)", MaxFileSize)

	// ErrNotRegularFile indicates that the file is not a regular file.
	ErrNotRegularFile = errors.New("not a regular file")
)

// ReadFile reads the named file located in the root provided, which is
// expected to contain untrusted content, like a cloned repository. The name is
// relative to the root and it cannot reference a location outside of it, not
// even through symbolic links. Only regular files (or symbolic links pointing
// to them) not larger than MaxFileSize can be read.
//
// The errors returned do not include the name of the file, as callers are in
// a better position to describe it (the name is relative to a root that may
// not mean anything to whoever reads the error).
func ReadFile(root *os.Root, name string) ([]byte, error) {
	// Check the file before opening it, as opening some special files (e.g.
	// named pipes) may block
	info, err := root.Stat(name)
	if err != nil {
		return nil, cause(err)
	}
	if !info.Mode().IsRegular() {
		return nil, ErrNotRegularFile
	}
	if info.Size() > MaxFileSize {
		return nil, ErrFileTooLarge
	}

	// Read file content, making sure the file opened is still a regular one
	// and that the limit is honored even if it has grown since it was checked
	f, err := root.Open(name)
	if err != nil {
		return nil, cause(err)
	}
	defer f.Close()
	if info, err = f.Stat(); err != nil {
		return nil, cause(err)
	}
	if !info.Mode().IsRegular() {
		return nil, ErrNotRegularFile
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxFileSize+1))
	if err != nil {
		return nil, cause(err)
	}
	if len(data) > MaxFileSize {
		return nil, ErrFileTooLarge
	}

	return data, nil
}

// ReadFirstFile reads the first of the named files that can be read, using
// ReadFile. When none of them can, the error returned is the one of the first
// file that exists but could not be read, if any, so that a missing file does
// not hide it.
func ReadFirstFile(root *os.Root, names ...string) ([]byte, error) {
	var firstErr error
	for _, name := range names {
		data, err := ReadFile(root, name)
		if err == nil {
			return data, nil
		}
		if firstErr == nil || errors.Is(firstErr, fs.ErrNotExist) {
			firstErr = err
		}
	}
	return nil, firstErr
}

// cause returns the underlying error of the path error provided, leaving out
// the operation and the path.
func cause(err error) error {
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		return pathErr.Err
	}
	return err
}
