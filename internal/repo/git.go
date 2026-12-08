package repo

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"sync/atomic"

	"github.com/artifacthub/hub/internal/limits"
	"github.com/go-git/go-billy/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/packfile"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/storer"
	"github.com/go-git/go-git/v5/plumbing/transport/client"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	"github.com/go-git/go-git/v5/storage/filesystem"
)

const (
	// DefaultMaxGitRepositorySize is the maximum size allowed for a git
	// repository when no other value has been configured.
	DefaultMaxGitRepositorySize = 8 << 30

	// MaxGitRepositorySizeKey is the configuration key of the maximum size
	// allowed for a git repository. It applies to the data received when
	// cloning it, to the sum of the sizes of the objects it contains, and to
	// the sum of the sizes of its files.
	MaxGitRepositorySizeKey = "limits.gitRepositorySize"

	// maxGitDeltaChainSize is the maximum allowed for the sum of the sizes of
	// the objects in a delta chain: an object stored as the changes to apply to
	// another object, which can be stored the same way, and so on. The whole
	// chain can be in memory at the same time when a repository is cloned. It
	// must be larger than maxGitObjectSize because the ref-delta check reserves
	// maxGitObjectSize for the unknown base object.
	maxGitDeltaChainSize = 256 << 20

	// maxDeltaHeaderSize is the maximum size of the two sizes a delta begins
	// with, each of them encoded using up to 9 bytes (63 bits).
	maxDeltaHeaderSize = 18

	// maxGitErrorSize is the maximum size read from the response to a git
	// request that failed, which is kept in memory to report the error.
	maxGitErrorSize = 64 << 10

	// maxGitNegotiationSize is the maximum size allowed for the data received
	// in addition to the content of a repository when it is cloned (plus a small
	// part of the size of the content, for how it is transferred). That data is
	// kept in memory, and processing it takes time.
	maxGitNegotiationSize = 2 << 20

	// maxGitObjectSize is the maximum size allowed for each of the objects
	// (files, mainly) of a git repository, matching GitHub's file size limit.
	// Objects are loaded in memory when a repository is cloned.
	maxGitObjectSize = 100 << 20

	// maxGitObjects is the maximum number of objects allowed in a git
	// repository, and also the maximum number of files and directories it can
	// have. Each of them takes some memory while cloning the repository, and
	// tiny files use more disk space than their size.
	maxGitObjects = 1 << 20

	// maxGitRefDeltasSize is the maximum allowed for the sum of the sizes of
	// all delta targets when a pack contains deltas identified by their hash.
	// It reserves maxGitObjectSize for the unknown base object.
	maxGitRefDeltasSize = maxGitDeltaChainSize - maxGitObjectSize
	_                   = uint(maxGitRefDeltasSize - 1)

	// maxGitLargeObjectThreshold is the size above which go-git streams packed
	// objects directly from disk instead of materializing them in memory.
	maxGitLargeObjectThreshold = 1 << 20

	// maxGitNameLength and maxGitPathLength are the maximum lengths allowed
	// for the name of a file or directory of a git repository and for its path,
	// relative to the root of the repository. They are the limits most file
	// systems have.
	maxGitNameLength = 255
	maxGitPathLength = 4096

	// maxGitPathsSize is the maximum allowed for the sum of the lengths of the
	// paths of all the files and directories of a git repository. Writing the
	// files of a repository takes memory and time in proportion to it. In some
	// large repositories that sum is about 10MiB.
	maxGitPathsSize = 64 << 20

	// maxGitRefsSize is the maximum size allowed for the list of references
	// advertised by a git server, which is kept in memory.
	maxGitRefsSize = 32 << 20

	// maxGitTreeDepth is the maximum number of nested directories allowed in a
	// git repository.
	maxGitTreeDepth = 256

	// gitRefsPath is the path, relative to the url of a repository, git clients
	// use to request the references advertised by the server.
	gitRefsPath = "/info/refs"
)

var (
	// ErrGitRepositoryTooLarge indicates that a git repository exceeds one of
	// the limits allowed.
	ErrGitRepositoryTooLarge = errors.New("git repository too large")

	// errGitPathTooLong indicates that a git repository contains a file or
	// directory whose name or path is longer than allowed.
	errGitPathTooLong = fmt.Errorf(
		"%w: it contains a name or a path longer than allowed (limits: %d and %d bytes)",
		ErrGitRepositoryTooLarge, maxGitNameLength, maxGitPathLength,
	)

	// errGitTooManyEntries indicates that a git repository contains more files
	// and directories than allowed.
	errGitTooManyEntries = fmt.Errorf(
		"%w: too many files and directories (limit: %d)",
		ErrGitRepositoryTooLarge, maxGitObjects,
	)

	// errGitTreeTooDeep indicates that a git repository nests directories
	// deeper than allowed.
	errGitTreeTooDeep = fmt.Errorf(
		"%w: directories nested too deep (limit: %d)",
		ErrGitRepositoryTooLarge, maxGitTreeDepth,
	)
)

// gitObjectTooLargeError returns an error indicating that a git repository
// contains an object of the size provided, which is larger than the limit.
func gitObjectTooLargeError(size, limit int64) error {
	return fmt.Errorf(
		"%w: it contains an object (a file, usually) larger than allowed (size: %d bytes, limit: %d bytes)",
		ErrGitRepositoryTooLarge, size, limit,
	)
}

// The size of the responses to the requests made by the git client is limited,
// which requires replacing the http client it uses by default.
func init() {
	gitClient := githttp.NewClient(&http.Client{Transport: gitTransport{}})
	client.InstallProtocol("http", gitClient)
	client.InstallProtocol("https", gitClient)
}

// gitFetch keeps track of the data received while cloning a repository, which
// is used to limit what is not content: content is stored on disk as it is
// received, but the rest is kept in memory by the git client.
type gitFetch struct {
	// received is the size of the responses received, not including the
	// references advertised by the server
	received atomic.Int64

	// stored is the size of the content received and stored so far
	stored atomic.Int64

	// failed indicates that receiving a response failed
	failed atomic.Bool
}

// checkReceived checks that the data received that is not content is within
// the limit allowed. Content is counted once it is stored, which happens right
// after receiving it, and it is transferred in small chunks with a header each.
func (f *gitFetch) checkReceived() error {
	stored := f.stored.Load()
	if f.received.Load()-stored > maxGitNegotiationSize+stored/64 {
		return fmt.Errorf("%w: too much data received in addition to its content", ErrGitRepositoryTooLarge)
	}
	return nil
}

// gitFetchKey is the context key used to provide the gitFetch the requests
// made using a context belong to.
type gitFetchKey struct{}

// withGitFetch returns a context that makes the git requests made using it
// part of the fetch provided.
func withGitFetch(ctx context.Context, fetch *gitFetch) context.Context {
	return context.WithValue(ctx, gitFetchKey{}, fetch)
}

// gitTransport is the round tripper used by the git client, which limits the
// size of the responses received:
//
//   - The references advertised by the server cannot exceed maxGitRefsSize.
//   - Responses to requests that are part of a fetch (see withGitFetch) can be
//     as large as the content they include, which is limited when it is stored,
//     plus maxGitNegotiationSize.
//   - Any other response cannot exceed maxGitRefsSize, as only the references
//     are requested out of a fetch.
//   - No more than maxGitErrorSize is read from the response to a request that
//     failed.
//
// Requests are sent using the default transport, so any restrictions applied
// to it are also enforced here. As it is not a *http.Transport, the options of
// the git client that set up TLS or a proxy for a single operation cannot be
// used.
type gitTransport struct{}

// RoundTrip implements the http.RoundTripper interface.
func (gitTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return nil, err
	}

	fetch, _ := req.Context().Value(gitFetchKey{}).(*gitFetch)
	switch {
	case resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices:
		resp.Body = limits.NewReadCloser(resp.Body, maxGitErrorSize)
	case fetch != nil && !strings.HasSuffix(req.URL.Path, gitRefsPath):
		resp.Body = &gitFetchBody{ReadCloser: resp.Body, fetch: fetch}
	default:
		resp.Body = &gitRefsBody{ReadCloser: limits.NewReadCloser(resp.Body, maxGitRefsSize)}
	}
	return resp, nil
}

// gitFetchBody is the body of a response that is part of a fetch.
type gitFetchBody struct {
	io.ReadCloser
	fetch *gitFetch
}

// Read implements the io.Reader interface. The body is closed as soon as the
// limit is exceeded, as the git client does not always do it when reading a
// response fails.
func (b *gitFetchBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.fetch.received.Add(int64(n))
	if limitErr := b.fetch.checkReceived(); limitErr != nil {
		_ = b.Close()
		n, err = 0, limitErr
	}
	if err != nil && !errors.Is(err, io.EOF) {
		b.fetch.failed.Store(true)
	}
	return n, err
}

// gitRefsBody is the body of a response with the references advertised by a
// git server, which cannot be larger than allowed.
type gitRefsBody struct {
	io.ReadCloser
}

// Read implements the io.Reader interface.
func (b *gitRefsBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if errors.Is(err, limits.ErrContentTooLarge) {
		err = fmt.Errorf("%w: list of references: %w", ErrGitRepositoryTooLarge, err)
	}
	return n, err
}

// limitedStorage is a git storage that only accepts packs (the content of a
// repository, as received when it is cloned) within some limits, which are
// checked before the pack is processed.
//
// The git library indexes a pack while it receives it, loading in memory each
// of the objects it contains to do so. A small pack can contain huge objects,
// as they are compressed and can be expressed as changes over other objects,
// so the size of the pack says nothing about the memory needed to process it.
type limitedStorage struct {
	*filesystem.Storage

	// ctx is the context of the operation the storage is used for. The git
	// library only uses it for the requests it makes
	ctx context.Context

	// fetch keeps track of the content received
	fetch *gitFetch

	// maxSize is the maximum size allowed for a pack, and also for the sum of
	// the sizes of the objects it contains
	maxSize int64

	// maxObjectSize is the maximum size allowed for a single object in a pack.
	// Defaults to maxGitObjectSize when not set.
	maxObjectSize int64
}

// PackfileWriter implements the storer.PackfileWriter interface. The pack
// written is kept in a file in the git directory until it is complete, and it
// only reaches the underlying storage if it is within the limits.
func (s *limitedStorage) PackfileWriter() (io.WriteCloser, error) {
	file, err := s.Filesystem().TempFile("", "incoming-pack-")
	if err != nil {
		return nil, err
	}
	return &packWriter{storage: s, file: file}, nil
}

// packWriter is the writer returned by limitedStorage to receive a pack.
type packWriter struct {
	storage *limitedStorage
	file    billy.File
	size    int64
	err     error
}

// Write implements the io.Writer interface.
func (w *packWriter) Write(p []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	if int64(len(p)) > w.storage.maxSize-w.size {
		w.err = fmt.Errorf("%w: %w", ErrGitRepositoryTooLarge, limits.ContentTooLargeError(w.storage.maxSize))
		return 0, w.err
	}
	n, err := w.file.Write(p)
	w.size += int64(n)
	w.storage.fetch.stored.Add(int64(n))
	w.err = err
	return n, err
}

// Close implements the io.Closer interface. The pack received is checked and
// passed to the underlying storage, unless it is empty (i.e. there was nothing
// to receive), or writing or receiving it failed. The git client also closes
// the writer in those cases, and reports the error that made it stop.
func (w *packWriter) Close() error {
	defer func() { _ = w.storage.Filesystem().Remove(w.file.Name()) }()
	defer w.file.Close()

	if w.err != nil || w.size == 0 || w.storage.fetch.failed.Load() {
		return nil
	}
	if err := w.storage.ctx.Err(); err != nil {
		return err
	}
	if _, err := w.file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	// The file is read as a stream: seeking is not needed to check a pack
	maxObjectSize := limits.OrDefault(w.storage.maxObjectSize, maxGitObjectSize)
	if err := checkPack(w.storage.ctx, struct{ io.Reader }{w.file}, w.storage.maxSize, maxObjectSize); err != nil {
		return err
	}
	if _, err := w.file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	dst, err := w.storage.Storage.PackfileWriter()
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, w.file); err != nil {
		_ = dst.Close()
		return err
	}
	return dst.Close()
}

// checkPack checks that the pack provided is within the limits allowed, which
// bound the memory and the disk space needed to process and store it:
//
//   - The number of objects it contains.
//   - The size of each object.
//   - The sum of the sizes of the objects (and of the deltas some of them are
//     stored as), which cannot be larger than the maximum provided.
//   - The sum of the sizes of the objects in each delta chain.
//
// Objects are not loaded in memory to check them. The checksum of the pack is
// verified as well, so that the git library does not find out it is wrong
// after processing it.
func checkPack(ctx context.Context, r io.Reader, maxSize, maxObjectSize int64) error {
	scanner := packfile.NewScanner(r)
	_, objects, err := scanner.Header()
	if err != nil {
		return fmt.Errorf("error reading pack: %w", err)
	}
	if objects > maxGitObjects {
		return fmt.Errorf("%w: too many objects (count: %d, limit: %d)", ErrGitRepositoryTooLarge, objects, maxGitObjects)
	}

	var (
		// totalSize is the sum of the sizes of the objects read so far
		totalSize int64

		// chains is the size of the delta chain each object is the last link
		// of, by the offset of the object in the pack
		chains = make(map[int64]int64)

		// deltasSize is the sum of the sizes of the objects stored as deltas,
		// and refDeltas indicates if any of them identifies the object it is
		// based on by its hash. The chain those objects belong to is not known
		// without processing the pack, so all the deltas (and the object the
		// first one is based on) are considered part of a single chain when
		// there is one of them. Servers do not send them when they support
		// identifying objects by their offset, which the git client asks for
		deltasSize int64
		refDeltas  bool
	)
	for range objects {
		if err := ctx.Err(); err != nil {
			return err
		}
		header, err := scanner.NextObjectHeader()
		if err != nil {
			return fmt.Errorf("error reading pack: %w", err)
		}
		if header.Length > maxObjectSize {
			return gitObjectTooLargeError(header.Length, maxObjectSize)
		}

		// The size in the header of a delta is the size of the changes it
		// contains. The size of the object they result in is available at
		// the beginning of its content. Both count: the former is read to
		// check the pack, and the latter is what the object takes
		size := header.Length
		chainSize := size
		if header.Type.IsDelta() {
			changes := &deltaHeader{}
			if _, _, err := scanner.NextObject(changes); err != nil {
				return fmt.Errorf("error reading pack: %w", err)
			}
			targetSize, err := changes.targetSize()
			if err != nil {
				return fmt.Errorf("error reading pack: %w", err)
			}
			if targetSize > maxObjectSize {
				return gitObjectTooLargeError(targetSize, maxObjectSize)
			}
			size += targetSize
			deltasSize += targetSize
			chainSize = targetSize
			if header.Type == plumbing.OFSDeltaObject {
				baseChainSize, ok := chains[header.OffsetReference]
				if !ok {
					return errors.New("error reading pack: delta based on an unknown object")
				}
				chainSize += baseChainSize
			} else {
				refDeltas = true
			}
		} else if _, _, err := scanner.NextObject(io.Discard); err != nil {
			return fmt.Errorf("error reading pack: %w", err)
		}
		chains[header.Offset] = chainSize

		if chainSize > maxGitDeltaChainSize {
			return fmt.Errorf(
				"%w: it contains objects that take too much memory to process (size: %d bytes, limit: %d bytes)",
				ErrGitRepositoryTooLarge, chainSize, maxGitDeltaChainSize,
			)
		}
		if refDeltas && deltasSize > maxGitRefDeltasSize {
			return fmt.Errorf(
				"%w: it is sent in a format (deltas based on objects identified by their hash) "+
					"that takes too much memory to process for its size (size: at least %d bytes, limit: %d bytes)",
				ErrGitRepositoryTooLarge, deltasSize, maxGitRefDeltasSize,
			)
		}
		if size > maxSize-totalSize {
			if totalSize <= math.MaxInt64-size {
				return fmt.Errorf(
					"%w: %w (size: at least %d bytes)",
					ErrGitRepositoryTooLarge, limits.ContentTooLargeError(maxSize), totalSize+size,
				)
			}
			return fmt.Errorf("%w: %w", ErrGitRepositoryTooLarge, limits.ContentTooLargeError(maxSize))
		}
		totalSize += size
	}
	if _, err := scanner.Checksum(); err != nil {
		return fmt.Errorf("error reading pack: %w", err)
	}
	return nil
}

// treeChecker checks that what a tree (the root directory of a commit) contains
// is within the limits allowed, which bound the memory, the time and the disk
// space needed to write its files:
//
//   - The number of files and directories.
//   - How deep they are located.
//   - The length of their names and paths, and the sum of the lengths of all
//     the paths.
//   - The sum of the sizes of the files, which cannot be larger than the
//     maximum set.
//
// Each object can be used by any number of files and directories, so a
// repository made of a few small objects can describe an arbitrary number of
// files of any size. For the same reason, each directory is only read once, no
// matter how many times it is used or how many trees are checked.
type treeChecker struct {
	ctx     context.Context
	storer  storer.EncodedObjectStorer
	maxSize int64
	trees   map[plumbing.Hash]treeUsage
}

// treeUsage represents what a tree takes.
type treeUsage struct {
	// size is the sum of the sizes of the files
	size int64

	// entries is the number of files and directories
	entries int64

	// height is the number of levels of directories
	height int

	// pathLength is the length of the longest path, and pathsSize is the sum
	// of the lengths of all the paths. Paths are relative to the tree
	pathLength int
	pathsSize  int64
}

// treeLocation represents where a tree is used.
type treeLocation struct {
	// depth is the number of directories the tree is located in
	depth int

	// pathLength is the length of the path of the tree
	pathLength int

	// entries is the number of entries the trees the tree is located in have,
	// not including the ones in their subdirectories. Those trees are kept in
	// memory while the tree is read
	entries int64
}

// newTreeChecker creates a new treeChecker instance.
func newTreeChecker(ctx context.Context, s storer.EncodedObjectStorer, maxSize int64) *treeChecker {
	return &treeChecker{
		ctx:     ctx,
		storer:  s,
		maxSize: maxSize,
		trees:   make(map[plumbing.Hash]treeUsage),
	}
}

// check checks the tree provided.
func (c *treeChecker) check(root plumbing.Hash) error {
	_, err := c.usage(root, treeLocation{})
	return err
}

// usage returns what the tree provided, used at the location given, takes.
// Limits apply to each tree: when one exceeds them, any tree using it does as
// well. The ones that depend on where the tree is used are checked every time.
func (c *treeChecker) usage(hash plumbing.Hash, location treeLocation) (treeUsage, error) {
	if location.depth > maxGitTreeDepth {
		return treeUsage{}, errGitTreeTooDeep
	}
	usage, ok := c.trees[hash]
	if !ok {
		var err error
		if usage, err = c.read(hash, location); err != nil {
			return treeUsage{}, err
		}
		c.trees[hash] = usage
	}
	if location.depth+usage.height > maxGitTreeDepth {
		return treeUsage{}, errGitTreeTooDeep
	}
	if usage.entries > 0 && joinedPathLength(location.pathLength, usage.pathLength) > maxGitPathLength {
		return treeUsage{}, errGitPathTooLong
	}
	return usage, nil
}

// joinedPathLength returns the length of the path that results from joining a
// path of the length provided, which can be empty, and a name or relative path
// of the length given.
func joinedPathLength(pathLength, nameLength int) int {
	if pathLength == 0 {
		return nameLength
	}
	return pathLength + 1 + nameLength
}

// read reads the tree provided, used at the location given, and returns what
// it takes.
func (c *treeChecker) read(hash plumbing.Hash, location treeLocation) (treeUsage, error) {
	if err := c.ctx.Err(); err != nil {
		return treeUsage{}, err
	}

	// The tree is kept in memory while its subdirectories are read, like the
	// trees it is located in, so entries are decoded incrementally and never
	// allocated past the remaining entry budget.
	entries, err := c.readTreeEntries(hash, maxGitObjects-location.entries)
	if err != nil {
		return treeUsage{}, err
	}
	location.entries += int64(len(entries))

	var usage treeUsage
	for _, entry := range entries {
		// Every entry counts, as all of them are processed when the tree is
		// written to disk: submodules are not cloned, but a directory is
		// created for each of them
		entryUsage := treeUsage{
			entries:    1,
			pathLength: entry.nameLength,
			pathsSize:  int64(entry.nameLength),
		}
		switch entry.mode {
		case filemode.Dir:
			dirUsage, err := c.usage(entry.hash, treeLocation{
				depth:      location.depth + 1,
				pathLength: joinedPathLength(location.pathLength, entry.nameLength),
				entries:    location.entries,
			})
			if err != nil {
				return treeUsage{}, err
			}
			entryUsage.size = dirUsage.size
			entryUsage.entries += dirUsage.entries
			entryUsage.height = dirUsage.height + 1
			if dirUsage.entries > 0 {
				// The path of every entry in the directory starts with the
				// name of the directory and a separator
				entryUsage.pathLength += 1 + dirUsage.pathLength
				entryUsage.pathsSize += dirUsage.pathsSize + dirUsage.entries*int64(entry.nameLength+1)
			}
		case filemode.Submodule:
		default:
			if entryUsage.size, err = c.storer.EncodedObjectSize(entry.hash); err != nil {
				return treeUsage{}, err
			}
		}

		if entryUsage.entries > maxGitObjects-usage.entries {
			return treeUsage{}, errGitTooManyEntries
		}
		if entryUsage.size > c.maxSize-usage.size {
			return treeUsage{}, fmt.Errorf("%w: %w", ErrGitRepositoryTooLarge, limits.ContentTooLargeError(c.maxSize))
		}
		if entryUsage.pathsSize > maxGitPathsSize-usage.pathsSize {
			return treeUsage{}, fmt.Errorf(
				"%w: the paths of its files and directories are too long in total (limit: %d bytes)",
				ErrGitRepositoryTooLarge, maxGitPathsSize,
			)
		}
		usage.size += entryUsage.size
		usage.entries += entryUsage.entries
		usage.height = max(usage.height, entryUsage.height)
		usage.pathLength = max(usage.pathLength, entryUsage.pathLength)
		usage.pathsSize += entryUsage.pathsSize
	}
	return usage, nil
}

// treeEntry holds the subset of a git tree entry needed by treeChecker.
type treeEntry struct {
	mode       filemode.FileMode
	nameLength int
	hash       plumbing.Hash
}

// readTreeEntries decodes a git tree object incrementally while enforcing
// maxEntries and maxGitNameLength so decoded entries and their backing slice
// never exceed the remaining entry budget. The parsing rules track go-git's
// object.Tree.Decode (v5.19.3).
func (c *treeChecker) readTreeEntries(hash plumbing.Hash, maxEntries int64) ([]treeEntry, error) {
	obj, err := c.storer.EncodedObject(plumbing.TreeObject, hash)
	if err != nil {
		return nil, err
	}
	reader, err := obj.Reader()
	if err != nil {
		return nil, err
	}
	defer reader.Close()

	// A tree entry has a <=6-byte mode and a <=255-byte name, so a 4 KiB
	// buffer lets ReadSlice bound each field without extra allocations.
	r := bufio.NewReaderSize(reader, 4096)
	var entries []treeEntry
	for {
		if len(entries)&1023 == 0 {
			if err := c.ctx.Err(); err != nil {
				return nil, err
			}
		}

		modeBytes, err := r.ReadSlice(' ')
		if err != nil {
			if errors.Is(err, io.EOF) {
				if len(modeBytes) != 0 {
					return nil, fmt.Errorf("%w: missing mode terminator", object.ErrMalformedTree)
				}
				break
			}
			if errors.Is(err, bufio.ErrBufferFull) {
				return nil, fmt.Errorf("%w: malformed mode", object.ErrMalformedTree)
			}
			return nil, err
		}
		mode, err := filemode.New(string(modeBytes[:len(modeBytes)-1]))
		if err != nil {
			return nil, fmt.Errorf("%w: malformed mode", object.ErrMalformedTree)
		}
		mode = canonicalTreeMode(mode)

		nameBytes, err := r.ReadSlice(0)
		if err != nil {
			if errors.Is(err, bufio.ErrBufferFull) {
				return nil, errGitPathTooLong
			}
			if errors.Is(err, io.EOF) {
				return nil, fmt.Errorf("%w: missing filename terminator", object.ErrMalformedTree)
			}
			return nil, err
		}
		nameLength := len(nameBytes) - 1
		if nameLength == 0 {
			return nil, fmt.Errorf("%w: empty filename", object.ErrMalformedTree)
		}
		if nameLength > maxGitNameLength {
			return nil, errGitPathTooLong
		}

		var entryHash plumbing.Hash
		if _, err := io.ReadFull(r, entryHash[:]); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return nil, fmt.Errorf("%w: truncated object id", object.ErrMalformedTree)
			}
			return nil, err
		}

		if int64(len(entries)) >= maxEntries {
			return nil, errGitTooManyEntries
		}
		if len(entries) == cap(entries) {
			nextCap := int(min(max(int64(cap(entries))*2, 16), maxEntries))
			grown := make([]treeEntry, len(entries), nextCap)
			copy(grown, entries)
			entries = grown
		}
		entries = append(entries, treeEntry{
			mode:       mode,
			nameLength: nameLength,
			hash:       entryHash,
		})
	}
	return entries, nil
}

// canonicalTreeMode normalizes raw git tree entry modes the same way go-git's
// object.Tree.Decode (v5.19.3) does.
func canonicalTreeMode(mode filemode.FileMode) filemode.FileMode {
	switch mode & 0o170000 {
	case 0o040000:
		return filemode.Dir
	case 0o100000:
		if mode&0o111 != 0 {
			return filemode.Executable
		}
		return filemode.Regular
	case 0o120000:
		return filemode.Symlink
	default:
		return filemode.Submodule
	}
}

// deltaHeader is a writer that keeps the beginning of the content of an object
// stored as the changes to apply to another object (a delta), which contains
// the size of both objects, and discards the rest.
type deltaHeader struct {
	data []byte
}

// Write implements the io.Writer interface.
func (h *deltaHeader) Write(p []byte) (int, error) {
	if missing := maxDeltaHeaderSize - len(h.data); missing > 0 {
		h.data = append(h.data, p[:min(missing, len(p))]...)
	}
	return len(p), nil
}

// targetSize returns the size of the object that results from applying the
// delta, which is the second of the sizes it begins with. Sizes are encoded
// using 7 bits per byte, least significant first, and the high bit of each
// byte indicates if more bytes follow.
func (h *deltaHeader) targetSize() (int64, error) {
	data := h.data
	var size int64
	for range 2 {
		size = 0
		for shift := 0; ; shift += 7 {
			if len(data) == 0 || shift > 56 {
				return 0, errors.New("invalid delta header")
			}
			b := data[0]
			data = data[1:]
			size |= int64(b&0x7f) << shift
			if b&0x80 == 0 {
				break
			}
		}
	}
	return size, nil
}
