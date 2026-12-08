package repo

import (
	"bytes"
	"cmp"
	"compress/zlib"
	"context"
	"crypto/sha1" // #nosec G505 -- checksum of test packs, as defined by the pack format
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/artifacthub/hub/internal/limits"
	"github.com/go-git/go-billy/v5/osfs"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/cache"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/storage/filesystem"
	"github.com/go-git/go-git/v5/storage/memory"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// zeroReader is an io.Reader that produces zero bytes without allocating large
// buffers in tests.
type zeroReader struct{}

// Read implements the io.Reader interface.
func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// expectedObjectTooLargeErr returns the error substring expected when a git
// object of the size provided exceeds limit.
func expectedObjectTooLargeErr(size, limit int64) string {
	return fmt.Sprintf("larger than allowed (size: %d bytes, limit: %d bytes)", size, limit)
}

// packObject represents an object of a pack created with newPack.
type packObject struct {
	typ     plumbing.ObjectType
	content []byte

	// zeros is the number of zero bytes to write as the object's content
	// instead of content, streamed without allocating a large buffer
	zeros int64

	// size is the size declared for the object, which is the size of its
	// content when not provided
	size int64

	// base is how many objects before this one the object it is based on is
	// located, when it is stored as the changes to apply to an object
	// identified by its position in the pack
	base int

	// distance is how many bytes before this one the object it is based on
	// is located, to be used instead of base to point to any location
	distance int
}

// newBlob returns a blob with a content of the size provided.
func newBlob(size int) packObject {
	return packObject{typ: plumbing.BlobObject, zeros: int64(size)}
}

// newDelta returns an object stored as the changes to apply to another object
// identified by its hash, which declare the size provided for the resulting
// object. No changes are included, as they are not needed to check a pack.
func newDelta(targetSize int64) packObject {
	content := binary.AppendUvarint(nil, 1)                     // Size of the base object
	content = binary.AppendUvarint(content, uint64(targetSize)) // #nosec G115 -- Size of the resulting object
	return packObject{typ: plumbing.REFDeltaObject, content: content}
}

// newOffsetDelta returns an object like the one returned by newDelta, based on
// the object located the number of positions provided before it in the pack.
func newOffsetDelta(targetSize int64, base int) packObject {
	o := newDelta(targetSize)
	o.typ = plumbing.OFSDeltaObject
	o.base = base
	return o
}

// newDeltaChain returns a blob followed by the number of objects provided, each
// of them based on the previous one, all of the size given.
func newDeltaChain(size int64, deltas int) []packObject {
	objects := make([]packObject, 0, deltas+1)
	objects = append(objects, newBlob(int(size)))
	for range deltas {
		objects = append(objects, newOffsetDelta(size, 1))
	}
	return objects
}

// newPack returns a pack with the objects provided, declaring the number of
// objects given.
func newPack(t *testing.T, declaredObjects uint32, objects ...packObject) []byte {
	t.Helper()

	var pack bytes.Buffer
	pack.WriteString("PACK")
	require.NoError(t, binary.Write(&pack, binary.BigEndian, uint32(2)))
	require.NoError(t, binary.Write(&pack, binary.BigEndian, declaredObjects))
	offsets := make([]int, 0, len(objects))
	for i, o := range objects {
		offsets = append(offsets, pack.Len())

		// Type and size: the first byte has the type and the lower 4 bits of
		// the size, and the rest of the size follows using 7 bits per byte
		size := o.size
		if size == 0 {
			if o.zeros > 0 {
				size = o.zeros
			} else {
				size = int64(len(o.content))
			}
		}
		b := byte(o.typ)<<4 | byte(size&0x0f) // #nosec G115 -- object types fit in 3 bits
		size >>= 4
		for size > 0 {
			pack.WriteByte(b | 0x80)
			b = byte(size & 0x7f)
			size >>= 7
		}
		pack.WriteByte(b)

		// Objects stored as changes include the object they are based on:
		// its hash, or how many bytes before it is located. The latter uses
		// 7 bits per byte, most significant first, each byte after the first
		// one adding one to the value to avoid redundant encodings
		switch o.typ {
		case plumbing.REFDeltaObject:
			pack.Write(make([]byte, 20))
		case plumbing.OFSDeltaObject:
			distance := o.distance
			if distance == 0 {
				distance = offsets[i] - offsets[i-o.base]
			}
			encoded := []byte{byte(distance & 0x7f)}
			for distance >>= 7; distance > 0; distance >>= 7 {
				distance--
				encoded = append([]byte{0x80 | byte(distance&0x7f)}, encoded...)
			}
			pack.Write(encoded)
		}

		zw := zlib.NewWriter(&pack)
		if o.zeros > 0 {
			_, err := io.CopyN(zw, zeroReader{}, o.zeros)
			require.NoError(t, err)
		} else {
			_, err := zw.Write(o.content)
			require.NoError(t, err)
		}
		require.NoError(t, zw.Close())
	}
	checksum := sha1.Sum(pack.Bytes()) // #nosec G401
	pack.Write(checksum[:])
	return pack.Bytes()
}

func TestCheckPack(t *testing.T) {
	t.Parallel()

	// maxSize is the repository size used unless a test case sets another one
	const maxSize = 1 << 30

	// deltaDataSize is the size of the deltas returned by newDelta when the
	// size of the object they result in takes 4 bytes. It counts as well
	const deltaDataSize = 5
	ctx := context.Background()

	t.Run("pack within the limits", func(t *testing.T) {
		t.Parallel()

		testCases := []struct {
			name    string
			objects []packObject
			maxSize int64
		}{
			{name: "no objects"},
			{name: "some objects", objects: []packObject{newBlob(10), newBlob(1 << 20), newDelta(1 << 20)}},
			{name: "object as large as allowed", objects: []packObject{newBlob(maxGitObjectSize)}},
			{name: "delta resulting in an object as large as allowed", objects: []packObject{newBlob(1), newDelta(maxGitObjectSize)}},
			{name: "delta based on a previous object", objects: []packObject{
				newBlob(10), newBlob(20), newOffsetDelta(1<<20, 2), newOffsetDelta(1<<20, 1),
			}},
			{name: "delta chain as large as allowed", objects: newDeltaChain(1<<20, maxGitDeltaChainSize>>20-1)},
			{name: "deltas based on objects identified by their hash as large as allowed", objects: []packObject{
				newBlob(1),
				newDelta(maxGitRefDeltasSize - maxGitObjectSize),
				newOffsetDelta(maxGitObjectSize/2, 1),
				newDelta(maxGitObjectSize - maxGitObjectSize/2),
			}},
			{
				name: "objects as large as the repository size allowed",
				objects: []packObject{
					newBlob(10 << 20), newBlob(10 << 20), newBlob(10 << 20),
					newBlob(10 << 20), newBlob(10 << 20), newBlob(10 << 20),
					newDelta(4<<20 - deltaDataSize),
				},
				maxSize: 64 << 20,
			},
		}
		for _, tc := range testCases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				pack := newPack(t, uint32(len(tc.objects)), tc.objects...) // #nosec G115
				require.NoError(t, checkPack(ctx, bytes.NewReader(pack), cmp.Or(tc.maxSize, maxSize), maxGitObjectSize))
			})
		}
	})

	t.Run("pack over the limits", func(t *testing.T) {
		t.Parallel()

		testCases := []struct {
			name            string
			declaredObjects uint32
			objects         []packObject
			maxSize         int64
			expectedErr     string
		}{
			{
				name:        "object larger than allowed",
				objects:     []packObject{newBlob(10), newBlob(maxGitObjectSize + 1)},
				expectedErr: expectedObjectTooLargeErr(maxGitObjectSize+1, maxGitObjectSize),
			},
			{
				// The content is not read, as it is rejected based on the size
				// declared, so it does not need to be available
				name:        "object declaring a size larger than allowed",
				objects:     []packObject{{typ: plumbing.BlobObject, size: 1 << 40}},
				expectedErr: expectedObjectTooLargeErr(1<<40, maxGitObjectSize),
			},
			{
				name:        "delta resulting in an object larger than allowed",
				objects:     []packObject{newBlob(1), newDelta(maxGitObjectSize + 1)},
				expectedErr: expectedObjectTooLargeErr(maxGitObjectSize+1, maxGitObjectSize),
			},
			{
				name:        "delta resulting in a huge object",
				objects:     []packObject{newBlob(1), newDelta(1 << 62)},
				expectedErr: expectedObjectTooLargeErr(1<<62, maxGitObjectSize),
			},
			{
				name:        "delta larger than allowed",
				objects:     []packObject{{typ: plumbing.REFDeltaObject, size: maxGitObjectSize + 1}},
				expectedErr: expectedObjectTooLargeErr(maxGitObjectSize+1, maxGitObjectSize),
			},
			{
				name: "objects larger than the repository size allowed",
				objects: []packObject{
					newBlob(10 << 20), newBlob(10 << 20), newBlob(10 << 20),
					newBlob(10 << 20), newBlob(10 << 20), newBlob(10 << 20),
					newDelta(4<<20 - deltaDataSize + 1),
				},
				maxSize: 64 << 20,
				expectedErr: fmt.Sprintf(
					"content too large (limit: %d bytes) (size: at least %d bytes)",
					64<<20, (64<<20)+1,
				),
			},
			{
				// Each object is small, but all the objects in the chain may
				// be needed in memory at once to get the last one
				name:    "delta chain larger than allowed",
				objects: newDeltaChain(1<<20, maxGitDeltaChainSize>>20),
				expectedErr: fmt.Sprintf(
					"objects that take too much memory to process (size: %d bytes, limit: %d bytes)",
					maxGitDeltaChainSize+(1<<20), maxGitDeltaChainSize,
				),
			},
			{
				// The objects these deltas are based on are not known, so
				// preceding offset deltas and hash-based deltas are all
				// counted toward the same budget
				name: "deltas based on objects identified by their hash larger than allowed",
				objects: []packObject{
					newBlob(1),
					newOffsetDelta(maxGitObjectSize, 1),
					newDelta(maxGitRefDeltasSize - maxGitObjectSize + 1),
				},
				expectedErr: fmt.Sprintf(
					"deltas based on objects identified by their hash) that takes too much memory to process for its size (size: at least %d bytes, limit: %d bytes)",
					maxGitRefDeltasSize+1, maxGitRefDeltasSize,
				),
			},
			{
				// Objects are not read, so they do not need to be available
				name:            "too many objects",
				declaredObjects: maxGitObjects + 1,
				expectedErr:     fmt.Sprintf("too many objects (count: %d, limit: %d)", maxGitObjects+1, maxGitObjects),
			},
		}
		for _, tc := range testCases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				declaredObjects := tc.declaredObjects
				if declaredObjects == 0 {
					declaredObjects = uint32(len(tc.objects)) // #nosec G115
				}
				pack := newPack(t, declaredObjects, tc.objects...)
				err := checkPack(ctx, bytes.NewReader(pack), cmp.Or(tc.maxSize, maxSize), maxGitObjectSize)
				require.ErrorIs(t, err, ErrGitRepositoryTooLarge)
				assert.Contains(t, err.Error(), tc.expectedErr)
			})
		}
	})

	t.Run("invalid pack", func(t *testing.T) {
		t.Parallel()

		validPack := newPack(t, 2, newBlob(1024), newBlob(1024))
		testCases := []struct {
			name string
			pack []byte
		}{
			{"empty", nil},
			{"not a pack", []byte("not a pack")},
			{"truncated", validPack[:len(validPack)/2]},
			{"fewer objects than declared", newPack(t, 3, newBlob(10))},
			{"object larger than declared", newPack(t, 1, packObject{typ: plumbing.BlobObject, content: make([]byte, 100), size: 10})},
			{"delta without the sizes of the objects", newPack(t, 1, packObject{typ: plumbing.REFDeltaObject, content: []byte{0x80}})},
			{"delta with a size that is too long", newPack(t, 1, packObject{
				typ:     plumbing.REFDeltaObject,
				content: append([]byte{1}, bytes.Repeat([]byte{0xff}, 12)...),
			})},
			{"delta based on a location where there is no object", newPack(t, 2, newBlob(1024), packObject{
				typ:      plumbing.OFSDeltaObject,
				content:  newDelta(10).content,
				distance: 3,
			})},
		}
		for _, tc := range testCases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				err := checkPack(ctx, bytes.NewReader(tc.pack), maxSize, maxGitObjectSize)
				require.Error(t, err)
				assert.NotErrorIs(t, err, ErrGitRepositoryTooLarge)
			})
		}
	})
}

// newTreeStorage returns a storage where the trees and blobs used to test
// checkTree are kept.
func newTreeStorage() *treeStorage {
	return &treeStorage{Storage: memory.NewStorage()}
}

// treeStorage is a storage with some helpers to add trees and blobs.
type treeStorage struct {
	*memory.Storage
}

// blob adds a blob of the size provided, returning its hash. Blobs of the same
// size are the same object.
func (s *treeStorage) blob(t *testing.T, size int) plumbing.Hash {
	t.Helper()
	obj := s.NewEncodedObject()
	obj.SetType(plumbing.BlobObject)
	w, err := obj.Writer()
	require.NoError(t, err)
	_, err = w.Write(make([]byte, size))
	require.NoError(t, err)
	require.NoError(t, w.Close())
	hash, err := s.SetEncodedObject(obj)
	require.NoError(t, err)
	return hash
}

// tree adds a tree with the entries provided, returning its hash.
func (s *treeStorage) tree(t *testing.T, entries ...object.TreeEntry) plumbing.Hash {
	t.Helper()
	obj := s.NewEncodedObject()
	require.NoError(t, (&object.Tree{Entries: entries}).Encode(obj))
	hash, err := s.SetEncodedObject(obj)
	require.NoError(t, err)
	return hash
}

// entries returns the number of entries requested, all of them using the mode
// and the object provided.
func entries(n int, mode filemode.FileMode, hash plumbing.Hash) []object.TreeEntry {
	list := make([]object.TreeEntry, 0, n)
	for i := range n {
		list = append(list, object.TreeEntry{Name: fmt.Sprintf("entry%06d", i), Mode: mode, Hash: hash})
	}
	return list
}

func TestTreeChecker(t *testing.T) {
	t.Parallel()

	const maxSize = 1 << 20
	checkTree := func(s *treeStorage, root plumbing.Hash) error {
		return newTreeChecker(context.Background(), s, maxSize).check(root)
	}

	// double returns a tree with two entries of the mode given, both of them
	// using the object provided
	double := func(t *testing.T, s *treeStorage, mode filemode.FileMode, hash plumbing.Hash) plumbing.Hash {
		t.Helper()
		return s.tree(t,
			object.TreeEntry{Name: "a", Mode: mode, Hash: hash},
			object.TreeEntry{Name: "b", Mode: mode, Hash: hash},
		)
	}

	t.Run("tree within the limits", func(t *testing.T) {
		t.Parallel()

		s := newTreeStorage()
		dir := s.tree(t,
			object.TreeEntry{Name: "a", Mode: filemode.Regular, Hash: s.blob(t, 1024)},
			object.TreeEntry{Name: "b", Mode: filemode.Executable, Hash: s.blob(t, 2048)},
			object.TreeEntry{Name: "c", Mode: filemode.Symlink, Hash: s.blob(t, 10)},
		)
		root := s.tree(t,
			object.TreeEntry{Name: "dir1", Mode: filemode.Dir, Hash: dir},
			object.TreeEntry{Name: "dir2", Mode: filemode.Dir, Hash: dir},
			object.TreeEntry{Name: "file", Mode: filemode.Regular, Hash: s.blob(t, 4096)},
		)

		require.NoError(t, checkTree(s, root))
	})

	t.Run("files as large as the size allowed", func(t *testing.T) {
		t.Parallel()

		s := newTreeStorage()
		root := s.tree(t, entries(maxSize/1024, filemode.Regular, s.blob(t, 1024))...)

		require.NoError(t, checkTree(s, root))
	})

	t.Run("empty tree", func(t *testing.T) {
		t.Parallel()

		s := newTreeStorage()
		require.NoError(t, checkTree(s, s.tree(t)))
	})

	t.Run("submodules are not read", func(t *testing.T) {
		t.Parallel()

		// The commit a submodule points to is not available in the repository
		s := newTreeStorage()
		root := s.tree(t,
			object.TreeEntry{Name: "file", Mode: filemode.Regular, Hash: s.blob(t, 10)},
			object.TreeEntry{Name: "module", Mode: filemode.Submodule, Hash: plumbing.NewHash("0123456789012345678901234567890123456789")},
		)

		require.NoError(t, checkTree(s, root))
	})

	t.Run("tree over the limits", func(t *testing.T) {
		t.Parallel()

		testCases := []struct {
			name        string
			root        func(t *testing.T, s *treeStorage) plumbing.Hash
			expectedErr string
		}{
			{
				name: "file used many times",
				root: func(t *testing.T, s *treeStorage) plumbing.Hash {
					return s.tree(t, entries(maxSize/1024+1, filemode.Regular, s.blob(t, 1024))...)
				},
				expectedErr: "content too large",
			},
			{
				name: "directory used many times",
				root: func(t *testing.T, s *treeStorage) plumbing.Hash {
					dir := s.tree(t, entries(16, filemode.Regular, s.blob(t, 1024))...)
					return s.tree(t, entries(maxSize/(16*1024)+1, filemode.Dir, dir)...)
				},
				expectedErr: "content too large",
			},
			{
				// Each directory contains the previous one twice, so the files
				// double at each level: 2^60 files described by 62 objects
				name: "directories doubling the files at each level",
				root: func(t *testing.T, s *treeStorage) plumbing.Hash {
					dir := s.tree(t, object.TreeEntry{Name: "f", Mode: filemode.Regular, Hash: s.blob(t, 1024)})
					for range 60 {
						dir = double(t, s, filemode.Dir, dir)
					}
					return dir
				},
				expectedErr: "content too large",
			},
			{
				// Empty files take no space, but each of them is a file
				name: "too many empty files",
				root: func(t *testing.T, s *treeStorage) plumbing.Hash {
					dir := s.tree(t, object.TreeEntry{Name: "f", Mode: filemode.Regular, Hash: s.blob(t, 0)})
					for range 60 {
						dir = double(t, s, filemode.Dir, dir)
					}
					return dir
				},
				expectedErr: "too many files and directories",
			},
			{
				// Directories count even when there are no files in them
				name: "too many empty directories",
				root: func(t *testing.T, s *treeStorage) plumbing.Hash {
					dir := s.tree(t)
					for range 60 {
						dir = double(t, s, filemode.Dir, dir)
					}
					return dir
				},
				expectedErr: "too many files and directories",
			},
			{
				// Submodules are not cloned, but a directory is created for
				// each of them
				name: "too many submodules",
				root: func(t *testing.T, s *treeStorage) plumbing.Hash {
					dir := s.tree(t, object.TreeEntry{
						Name: "m",
						Mode: filemode.Submodule,
						Hash: plumbing.NewHash("0123456789012345678901234567890123456789"),
					})
					for range 60 {
						dir = double(t, s, filemode.Dir, dir)
					}
					return dir
				},
				expectedErr: "too many files and directories",
			},
			{
				// The directories are kept in memory while the ones they
				// contain are read, so the last one, which is not available,
				// must not be read
				name: "wide directories nested in each other",
				root: func(t *testing.T, s *treeStorage) plumbing.Hash {
					dir := plumbing.NewHash("0123456789012345678901234567890123456789")
					for range 3 {
						wide := entries(400_000, filemode.Regular, s.blob(t, 0))
						wide[0].Mode = filemode.Dir
						wide[0].Hash = dir
						dir = s.tree(t, wide...)
					}
					return dir
				},
				expectedErr: "too many files and directories",
			},
			{
				// A few objects describing many files with long paths, whose
				// number and size are within the limits
				name: "paths too long in total",
				root: func(t *testing.T, s *treeStorage) plumbing.Hash {
					dir := s.tree(t, object.TreeEntry{Name: "f", Mode: filemode.Regular, Hash: s.blob(t, 0)})
					for range 14 {
						dir = double(t, s, filemode.Dir, dir)
					}
					for range 15 {
						dir = s.tree(t, object.TreeEntry{Name: strings.Repeat("d", 200), Mode: filemode.Dir, Hash: dir})
					}
					return dir
				},
				expectedErr: "too long in total",
			},
			{
				name: "name too long",
				root: func(t *testing.T, s *treeStorage) plumbing.Hash {
					return s.tree(t, object.TreeEntry{
						Name: strings.Repeat("a", maxGitNameLength+1),
						Mode: filemode.Regular,
						Hash: s.blob(t, 0),
					})
				},
				expectedErr: "name or a path longer than allowed",
			},
			{
				name: "path too long",
				root: func(t *testing.T, s *treeStorage) plumbing.Hash {
					dir := s.tree(t, object.TreeEntry{Name: "f", Mode: filemode.Regular, Hash: s.blob(t, 0)})
					for range maxGitPathLength/(maxGitNameLength+1) + 1 {
						dir = s.tree(t, object.TreeEntry{Name: strings.Repeat("d", maxGitNameLength), Mode: filemode.Dir, Hash: dir})
					}
					return dir
				},
				expectedErr: "name or a path longer than allowed",
			},
			{
				// A directory used in two places, whose paths are only too
				// long in the second one, read after the first one
				name: "path too long where a directory is used again",
				root: func(t *testing.T, s *treeStorage) plumbing.Hash {
					shared := s.tree(t, object.TreeEntry{Name: "f", Mode: filemode.Regular, Hash: s.blob(t, 0)})
					for range 8 {
						shared = s.tree(t, object.TreeEntry{Name: strings.Repeat("d", maxGitNameLength), Mode: filemode.Dir, Hash: shared})
					}
					long := shared
					for range 8 {
						long = s.tree(t, object.TreeEntry{Name: strings.Repeat("e", maxGitNameLength), Mode: filemode.Dir, Hash: long})
					}
					return s.tree(t,
						object.TreeEntry{Name: "a", Mode: filemode.Dir, Hash: shared},
						object.TreeEntry{Name: "b", Mode: filemode.Dir, Hash: long},
					)
				},
				expectedErr: "name or a path longer than allowed",
			},
			{
				// A directory used at two levels, which is only too deep in
				// the second one, read after the first one
				name: "directory nested too deep where it is used again",
				root: func(t *testing.T, s *treeStorage) plumbing.Hash {
					shared := s.tree(t, object.TreeEntry{Name: "file", Mode: filemode.Regular, Hash: s.blob(t, 1)})
					for i := range maxGitTreeDepth / 2 {
						shared = s.tree(t, object.TreeEntry{Name: fmt.Sprintf("dir%d", i), Mode: filemode.Dir, Hash: shared})
					}
					deep := shared
					for i := range maxGitTreeDepth/2 + 1 {
						deep = s.tree(t, object.TreeEntry{Name: fmt.Sprintf("deep%d", i), Mode: filemode.Dir, Hash: deep})
					}
					return s.tree(t,
						object.TreeEntry{Name: "a", Mode: filemode.Dir, Hash: shared},
						object.TreeEntry{Name: "b", Mode: filemode.Dir, Hash: deep},
					)
				},
				expectedErr: "directories nested too deep",
			},
			{
				name: "directories nested too deep",
				root: func(t *testing.T, s *treeStorage) plumbing.Hash {
					dir := s.tree(t, object.TreeEntry{Name: "file", Mode: filemode.Regular, Hash: s.blob(t, 1)})
					for i := range maxGitTreeDepth + 1 {
						dir = s.tree(t, object.TreeEntry{Name: fmt.Sprintf("dir%d", i), Mode: filemode.Dir, Hash: dir})
					}
					return dir
				},
				expectedErr: "directories nested too deep",
			},
		}
		for _, tc := range testCases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				s := newTreeStorage()
				err := checkTree(s, tc.root(t, s))
				require.ErrorIs(t, err, ErrGitRepositoryTooLarge)
				assert.Contains(t, err.Error(), tc.expectedErr)
			})
		}
	})

	t.Run("directories nested as deep as allowed", func(t *testing.T) {
		t.Parallel()

		s := newTreeStorage()
		dir := s.tree(t, object.TreeEntry{Name: "file", Mode: filemode.Regular, Hash: s.blob(t, 1)})
		for i := range maxGitTreeDepth {
			dir = s.tree(t, object.TreeEntry{Name: fmt.Sprintf("dir%d", i), Mode: filemode.Dir, Hash: dir})
		}

		require.NoError(t, checkTree(s, dir))
	})

	t.Run("names and paths as long as allowed", func(t *testing.T) {
		t.Parallel()

		// A file in 16 directories. Their names and the separators take
		// exactly the length allowed for a path
		const (
			dirs           = 16
			fileNameLength = maxGitNameLength - 1
		)
		s := newTreeStorage()
		dir := s.tree(t, object.TreeEntry{
			Name: strings.Repeat("f", fileNameLength),
			Mode: filemode.Regular,
			Hash: s.blob(t, 0),
		})
		for i := range dirs {
			nameLength := maxGitNameLength
			if i == 0 {
				nameLength = maxGitPathLength - fileNameLength - 1 - (dirs-1)*(maxGitNameLength+1)
			}
			dir = s.tree(t, object.TreeEntry{Name: strings.Repeat("d", nameLength), Mode: filemode.Dir, Hash: dir})
		}
		require.NoError(t, checkTree(s, dir))

		// One more byte in the path is not allowed
		dir = s.tree(t, object.TreeEntry{Name: "d", Mode: filemode.Dir, Hash: dir})
		require.ErrorIs(t, checkTree(s, dir), ErrGitRepositoryTooLarge)
	})

	t.Run("trees checked with the same checker are only read once", func(t *testing.T) {
		t.Parallel()

		s := newTreeStorage()
		dir := s.tree(t, entries(16, filemode.Regular, s.blob(t, 1024))...)
		root1 := s.tree(t, object.TreeEntry{Name: "dir", Mode: filemode.Dir, Hash: dir})
		root2 := s.tree(t, entries(2, filemode.Dir, dir)...)
		checker := newTreeChecker(context.Background(), s, maxSize)

		require.NoError(t, checker.check(root1))
		require.NoError(t, checker.check(root2))
		assert.Len(t, checker.trees, 3)
		assert.Equal(t, treeUsage{
			size:       32 << 10,
			entries:    34,
			height:     1,
			pathLength: len("entry000000/entry000000"),
			pathsSize:  int64(2 * (len("entry000000") + 16*len("entry000000/entry000000"))),
		}, checker.trees[root2])
	})

	t.Run("operation canceled", func(t *testing.T) {
		t.Parallel()

		s := newTreeStorage()
		root := s.tree(t, object.TreeEntry{Name: "file", Mode: filemode.Regular, Hash: s.blob(t, 1)})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		require.ErrorIs(t, newTreeChecker(ctx, s, maxSize).check(root), context.Canceled)
	})

	t.Run("object not available", func(t *testing.T) {
		t.Parallel()

		s := newTreeStorage()
		root := s.tree(t, object.TreeEntry{Name: "file", Mode: filemode.Regular, Hash: plumbing.NewHash("0123456789012345678901234567890123456789")})

		err := checkTree(s, root)
		require.Error(t, err)
		assert.NotErrorIs(t, err, ErrGitRepositoryTooLarge)
	})

	storeRawTree := func(t *testing.T, s *treeStorage, raw []byte) plumbing.Hash {
		t.Helper()
		obj := s.NewEncodedObject()
		obj.SetType(plumbing.TreeObject)
		w, err := obj.Writer()
		require.NoError(t, err)
		_, err = w.Write(raw)
		require.NoError(t, err)
		require.NoError(t, w.Close())
		h, err := s.SetEncodedObject(obj)
		require.NoError(t, err)
		return h
	}

	t.Run("readTreeEntries enforces entry budget while decoding", func(t *testing.T) {
		t.Parallel()

		s := newTreeStorage()
		blobHash := s.blob(t, 1)
		emptyTree := s.tree(t)
		root := s.tree(t, entries(5, filemode.Regular, blobHash)...)
		checker := newTreeChecker(context.Background(), s, maxSize)

		// Empty tree is allowed even with a zero remaining budget; non-empty is not
		got, err := checker.readTreeEntries(emptyTree, 0)
		require.NoError(t, err)
		assert.Empty(t, got)
		_, err = checker.readTreeEntries(root, 0)
		require.ErrorIs(t, err, errGitTooManyEntries)

		// Exact budget succeeds and caps slice capacity to the budget
		got, err = checker.readTreeEntries(root, 5)
		require.NoError(t, err)
		assert.Len(t, got, 5)
		assert.LessOrEqual(t, cap(got), 5)

		// Budget exceeded stops before reading trailing malformed bytes
		var rawWithBadTail bytes.Buffer
		for i := range 3 {
			fmt.Fprintf(&rawWithBadTail, "100644 f%d\x00", i)
			rawWithBadTail.Write(blobHash[:])
		}
		rawWithBadTail.WriteString("not-a-valid-trailing-entry")
		badTailTree := storeRawTree(t, s, rawWithBadTail.Bytes())
		_, err = checker.readTreeEntries(badTailTree, 2)
		require.ErrorIs(t, err, errGitTooManyEntries)
	})

	t.Run("readTreeEntries matches go-git object.GetTree for non-canonical modes", func(t *testing.T) {
		t.Parallel()

		s := newTreeStorage()
		blobHash := s.blob(t, 1)
		modes := []string{"40000", "40755", "100644", "100664", "100755", "100775", "120000", "120777", "160000", "0", "20000"}
		var raw bytes.Buffer
		for i, m := range modes {
			fmt.Fprintf(&raw, "%s entry-%d\x00", m, i)
			raw.Write(blobHash[:])
		}
		treeHash := storeRawTree(t, s, raw.Bytes())

		goGitTree, err := object.GetTree(s, treeHash)
		require.NoError(t, err)
		got, err := newTreeChecker(context.Background(), s, maxSize).readTreeEntries(treeHash, maxGitObjects)
		require.NoError(t, err)
		require.Len(t, got, len(goGitTree.Entries))
		for i, want := range goGitTree.Entries {
			assert.Equal(t, want.Mode, got[i].mode, "mode %s", modes[i])
			assert.Equal(t, len(want.Name), got[i].nameLength, "mode %s", modes[i])
			assert.Equal(t, want.Hash, got[i].hash, "mode %s", modes[i])
		}
	})

	t.Run("malformed and overly long tree entries are rejected", func(t *testing.T) {
		t.Parallel()

		s := newTreeStorage()
		// Filename longer than bufio's 4 KiB buffer is rejected as path too long
		longNameTree := storeRawTree(t, s, append([]byte("100644 "), append(bytes.Repeat([]byte("a"), 5000), 0)...))
		require.ErrorIs(t, checkTree(s, longNameTree), ErrGitRepositoryTooLarge)

		// Malformed mode, missing terminators, empty filename, or truncated hash return ErrMalformedTree
		for _, raw := range [][]byte{
			[]byte("100644"),
			bytes.Repeat([]byte("1"), 5000),
			[]byte("invalid file\x00" + strings.Repeat("a", 20)),
			[]byte("100644 file"),
			[]byte("100644 \x00" + strings.Repeat("a", 20)),
			[]byte("100644 file\x00"),
			[]byte("100644 file\x00short"),
		} {
			h := storeRawTree(t, s, raw)
			err := checkTree(s, h)
			require.ErrorIs(t, err, object.ErrMalformedTree)
			assert.NotErrorIs(t, err, ErrGitRepositoryTooLarge)
		}
	})
}

func TestCheckPackCanceled(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := checkPack(ctx, bytes.NewReader(newPack(t, 1, newBlob(10))), 1<<20, maxGitObjectSize)
	require.ErrorIs(t, err, context.Canceled)
}

func TestLimitedStorage(t *testing.T) {
	t.Parallel()

	const maxSize = 1 << 20

	// newStorage returns a limitedStorage that keeps the packs received in a
	// directory, which is returned as well
	newStorage := func(t *testing.T) (*limitedStorage, string) {
		t.Helper()
		dir := t.TempDir()
		return &limitedStorage{
			Storage: filesystem.NewStorage(osfs.New(dir), cache.NewObjectLRUDefault()),
			ctx:     context.Background(),
			fetch:   &gitFetch{},
			maxSize: maxSize,
		}, dir
	}

	// listPacks returns the packs stored and the ones being received
	listPacks := func(t *testing.T, dir string) (stored, incoming []string) {
		t.Helper()
		entries, err := os.ReadDir(dir)
		require.NoError(t, err)
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "incoming-pack-") {
				incoming = append(incoming, e.Name())
			}
		}
		entries, err = os.ReadDir(dir + "/objects/pack")
		if !os.IsNotExist(err) {
			require.NoError(t, err)
		}
		for _, e := range entries {
			stored = append(stored, e.Name())
		}
		return stored, incoming
	}

	t.Run("pack within the limits is stored", func(t *testing.T) {
		t.Parallel()

		storage, dir := newStorage(t)
		content := []byte("content of the file")
		pack := newPack(t, 1, packObject{typ: plumbing.BlobObject, content: content})

		w, err := storage.PackfileWriter()
		require.NoError(t, err)
		// Written in several chunks, as it happens when it is received
		_, err = io.Copy(w, newChunksReader(pack, 7))
		require.NoError(t, err)
		require.NoError(t, w.Close())
		assert.Equal(t, int64(len(pack)), storage.fetch.stored.Load())

		obj, err := storage.EncodedObject(plumbing.BlobObject, plumbing.ComputeHash(plumbing.BlobObject, content))
		require.NoError(t, err)
		assert.Equal(t, int64(len(content)), obj.Size())
		stored, incoming := listPacks(t, dir)
		assert.Len(t, stored, 2, "pack and index expected")
		assert.Empty(t, incoming)
	})

	t.Run("pack over the limits is not stored", func(t *testing.T) {
		t.Parallel()

		storage, dir := newStorage(t)
		pack := newPack(t, 2, newBlob(1), newDelta(maxGitObjectSize+1))
		require.Less(t, len(pack), maxSize, "the pack itself must be small")

		w, err := storage.PackfileWriter()
		require.NoError(t, err)
		_, err = w.Write(pack)
		require.NoError(t, err)
		require.ErrorIs(t, w.Close(), ErrGitRepositoryTooLarge)

		stored, incoming := listPacks(t, dir)
		assert.Empty(t, stored)
		assert.Empty(t, incoming)
	})

	t.Run("pack larger than the repository size allowed is not stored", func(t *testing.T) {
		t.Parallel()

		storage, dir := newStorage(t)
		w, err := storage.PackfileWriter()
		require.NoError(t, err)
		_, err = w.Write(make([]byte, maxSize))
		require.NoError(t, err)

		// No more content is accepted once the limit is reached
		for range 2 {
			n, err := w.Write([]byte{0})
			require.ErrorIs(t, err, ErrGitRepositoryTooLarge)
			require.ErrorIs(t, err, limits.ErrContentTooLarge)
			assert.Zero(t, n)
		}
		require.NoError(t, w.Close())

		stored, incoming := listPacks(t, dir)
		assert.Empty(t, stored)
		assert.Empty(t, incoming)
	})

	t.Run("pack is not checked when the operation has been canceled", func(t *testing.T) {
		t.Parallel()

		storage, dir := newStorage(t)
		ctx, cancel := context.WithCancel(context.Background())
		storage.ctx = ctx
		w, err := storage.PackfileWriter()
		require.NoError(t, err)
		_, err = w.Write(newPack(t, 1, newBlob(10)))
		require.NoError(t, err)
		cancel()
		require.ErrorIs(t, w.Close(), context.Canceled)

		stored, incoming := listPacks(t, dir)
		assert.Empty(t, stored)
		assert.Empty(t, incoming)
	})

	t.Run("pack is not checked when receiving it failed", func(t *testing.T) {
		t.Parallel()

		// The pack is complete and valid, but the response it came in was not
		storage, dir := newStorage(t)
		w, err := storage.PackfileWriter()
		require.NoError(t, err)
		_, err = w.Write(newPack(t, 1, newBlob(10)))
		require.NoError(t, err)
		storage.fetch.failed.Store(true)
		require.NoError(t, w.Close())

		stored, incoming := listPacks(t, dir)
		assert.Empty(t, stored)
		assert.Empty(t, incoming)
	})

	t.Run("pack with a wrong checksum is not stored", func(t *testing.T) {
		t.Parallel()

		storage, dir := newStorage(t)
		pack := newPack(t, 1, newBlob(10))
		pack[len(pack)-1] ^= 0xff
		w, err := storage.PackfileWriter()
		require.NoError(t, err)
		_, err = w.Write(pack)
		require.NoError(t, err)
		err = w.Close()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "checksum mismatch")

		stored, incoming := listPacks(t, dir)
		assert.Empty(t, stored)
		assert.Empty(t, incoming)
	})

	t.Run("nothing is stored when no pack is received", func(t *testing.T) {
		t.Parallel()

		storage, dir := newStorage(t)
		w, err := storage.PackfileWriter()
		require.NoError(t, err)
		require.NoError(t, w.Close())

		stored, incoming := listPacks(t, dir)
		assert.Empty(t, stored)
		assert.Empty(t, incoming)
	})
}

// newChunksReader returns a reader that provides the data given in chunks of
// the size provided.
func newChunksReader(data []byte, size int) io.Reader {
	return &chunksReader{data: data, size: size}
}

// chunksReader is the reader returned by newChunksReader.
type chunksReader struct {
	data []byte
	size int
}

// Read implements the io.Reader interface.
func (r *chunksReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	n := copy(p, r.data[:min(r.size, len(r.data))])
	r.data = r.data[n:]
	return n, nil
}

func TestGitTransport(t *testing.T) {
	t.Parallel()

	// newServer returns a server that answers every request with the status
	// and a body of the size provided
	newServer := func(t *testing.T, status, size int) string {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = w.Write(make([]byte, size))
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}

	// get sends a request using the transport and reads the response
	get := func(t *testing.T, ctx context.Context, url string) ([]byte, error) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		require.NoError(t, err)
		resp, err := gitTransport{}.RoundTrip(req)
		require.NoError(t, err)
		data, err := io.ReadAll(resp.Body)
		require.NoError(t, resp.Body.Close())
		return data, err
	}

	const (
		refsPath    = "/owner/repo/info/refs"
		contentPath = "/owner/repo/git-upload-pack"
	)

	t.Run("references", func(t *testing.T) {
		t.Parallel()

		ctx := withGitFetch(context.Background(), &gitFetch{})
		data, err := get(t, ctx, newServer(t, http.StatusOK, maxGitRefsSize)+refsPath)
		require.NoError(t, err)
		assert.Len(t, data, maxGitRefsSize)

		_, err = get(t, ctx, newServer(t, http.StatusOK, maxGitRefsSize+1)+refsPath)
		require.ErrorIs(t, err, ErrGitRepositoryTooLarge)
		require.ErrorIs(t, err, limits.ErrContentTooLarge)
		assert.Contains(t, err.Error(), "list of references")
	})

	t.Run("response that is not part of a fetch", func(t *testing.T) {
		t.Parallel()

		_, err := get(t, context.Background(), newServer(t, http.StatusOK, maxGitRefsSize+1)+contentPath)
		require.ErrorIs(t, err, ErrGitRepositoryTooLarge)
	})

	t.Run("response that is part of a fetch", func(t *testing.T) {
		t.Parallel()

		// As much data as allowed when no content has been stored
		fetch := &gitFetch{}
		data, err := get(t, withGitFetch(context.Background(), fetch), newServer(t, http.StatusOK, maxGitNegotiationSize)+contentPath)
		require.NoError(t, err)
		assert.Len(t, data, maxGitNegotiationSize)
		assert.Equal(t, int64(maxGitNegotiationSize), fetch.received.Load())

		assert.False(t, fetch.failed.Load())

		// What is received counts for the following responses as well
		_, err = get(t, withGitFetch(context.Background(), fetch), newServer(t, http.StatusOK, 1)+contentPath)
		require.ErrorIs(t, err, ErrGitRepositoryTooLarge)
		assert.Contains(t, err.Error(), "in addition to its content")
		assert.True(t, fetch.failed.Load())

		// Content that has been stored is not limited here
		fetch = &gitFetch{}
		fetch.stored.Store(64 << 20)
		data, err = get(t, withGitFetch(context.Background(), fetch), newServer(t, http.StatusOK, 64<<20)+contentPath)
		require.NoError(t, err)
		assert.Len(t, data, 64<<20)
	})

	t.Run("response to a request that failed", func(t *testing.T) {
		t.Parallel()

		for _, status := range []int{http.StatusFound, http.StatusNotFound, http.StatusInternalServerError} {
			for _, path := range []string{refsPath, contentPath} {
				fetch := &gitFetch{}
				ctx := withGitFetch(context.Background(), fetch)

				data, err := get(t, ctx, newServer(t, status, maxGitErrorSize)+path)
				require.NoError(t, err)
				assert.Len(t, data, maxGitErrorSize)

				data, err = get(t, ctx, newServer(t, status, 10*maxGitErrorSize)+path)
				require.ErrorIs(t, err, limits.ErrContentTooLarge)
				assert.Len(t, data, maxGitErrorSize)
				assert.Zero(t, fetch.received.Load())
			}
		}
	})
}

func TestGitFetchCheckReceived(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name     string
		received int64
		stored   int64
		tooMuch  bool
	}{
		{"nothing received", 0, 0, false},
		{"no content, as much data as allowed", maxGitNegotiationSize, 0, false},
		{"no content, more data than allowed", maxGitNegotiationSize + 1, 0, true},
		{"only content", 1 << 30, 1 << 30, false},
		{"content and as much data as allowed", 1<<30 + maxGitNegotiationSize + 1<<30/64, 1 << 30, false},
		{"content and more data than allowed", 1<<30 + maxGitNegotiationSize + 1<<30/64 + 1, 1 << 30, true},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			fetch := &gitFetch{}
			fetch.received.Store(tc.received)
			fetch.stored.Store(tc.stored)
			err := fetch.checkReceived()
			if tc.tooMuch {
				require.ErrorIs(t, err, ErrGitRepositoryTooLarge)
			} else {
				require.NoError(t, err)
			}
		})
	}
}
