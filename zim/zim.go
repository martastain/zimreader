// Package zim implements a read-only, pure-Go reader for the openZIM file format
// (https://wiki.openzim.org/wiki/ZIM_file_format). It supports both the old
// (namespaced A/I/-) and the new (C/M/W/X) layouts, zstd and xz compressed
// clusters and extended (64-bit offset) clusters.
package zim

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
)

const magicNumber = 72173914

const (
	mimeRedirect   = 0xffff
	mimeLinkTarget = 0xfffe
	mimeDeleted    = 0xfffd
)

var ErrNotFound = errors.New("zim: entry not found")

// Header is the fixed 80-byte ZIM header.
type Header struct {
	MajorVersion  uint16
	MinorVersion  uint16
	UUID          [16]byte
	EntryCount    uint32
	ClusterCount  uint32
	PathPtrPos    uint64
	TitlePtrPos   uint64
	ClusterPtrPos uint64
	MimeListPos   uint64
	MainPage      uint32
	LayoutPage    uint32
	ChecksumPos   uint64
}

// Archive is an open ZIM file. It is safe for concurrent use.
type Archive struct {
	f      *os.File
	size   int64
	Header Header
	mimes  []string

	// NewNamespaceScheme is true for ZIM >= 6.1 files where all content lives
	// in the 'C' namespace.
	NewNamespaceScheme bool

	cache *clusterCache

	titleOnce   sync.Once
	titleIdx    *titleIndex
	titleIdxErr error

	wordIdx atomic.Pointer[WordIndex]
}

// Entry is a directory entry.
type Entry struct {
	a         *Archive
	Index     uint32
	Mime      uint16
	Namespace byte
	Path      string
	title     string
	redirect  uint32
	cluster   uint32
	blob      uint32
}

func (e *Entry) Title() string {
	if e.title == "" {
		return e.Path
	}
	return e.title
}

func (e *Entry) IsRedirect() bool { return e.Mime == mimeRedirect }

func (e *Entry) MimeType() string {
	if int(e.Mime) < len(e.a.mimes) {
		return e.a.mimes[e.Mime]
	}
	return ""
}

// FullPath returns namespace/path as used in ZIM-internal URLs.
func (e *Entry) FullPath() string { return string(e.Namespace) + "/" + e.Path }

// Open opens a ZIM file.
func Open(name string) (*Archive, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	a := &Archive{f: f, size: st.Size(), cache: newClusterCache(16)}
	if err := a.readHeader(); err != nil {
		f.Close()
		return nil, err
	}
	return a, nil
}

func (a *Archive) Close() error { return a.f.Close() }

func (a *Archive) readAt(n int, off int64) ([]byte, error) {
	b := make([]byte, n)
	if _, err := a.f.ReadAt(b, off); err != nil && !(err == io.EOF && off+int64(n) <= a.size) {
		return nil, err
	}
	return b, nil
}

func (a *Archive) readHeader() error {
	b, err := a.readAt(80, 0)
	if err != nil {
		return err
	}
	le := binary.LittleEndian
	if le.Uint32(b[0:]) != magicNumber {
		return errors.New("zim: not a ZIM file (bad magic)")
	}
	h := &a.Header
	h.MajorVersion = le.Uint16(b[4:])
	h.MinorVersion = le.Uint16(b[6:])
	copy(h.UUID[:], b[8:24])
	h.EntryCount = le.Uint32(b[24:])
	h.ClusterCount = le.Uint32(b[28:])
	h.PathPtrPos = le.Uint64(b[32:])
	h.TitlePtrPos = le.Uint64(b[40:])
	h.ClusterPtrPos = le.Uint64(b[48:])
	h.MimeListPos = le.Uint64(b[56:])
	h.MainPage = le.Uint32(b[64:])
	h.LayoutPage = le.Uint32(b[68:])
	h.ChecksumPos = le.Uint64(b[72:])
	a.NewNamespaceScheme = h.MajorVersion >= 6 && h.MinorVersion >= 1

	// MIME type list: zero-terminated strings ending with an empty string.
	mb, err := a.readAt(4096, int64(h.MimeListPos))
	if err != nil {
		return err
	}
	for {
		i := bytes.IndexByte(mb, 0)
		if i <= 0 {
			break
		}
		a.mimes = append(a.mimes, string(mb[:i]))
		mb = mb[i+1:]
	}
	return nil
}

// EntryAt returns the entry with the given index (in path order).
func (a *Archive) EntryAt(idx uint32) (*Entry, error) {
	if idx >= a.Header.EntryCount {
		return nil, fmt.Errorf("zim: entry index %d out of range", idx)
	}
	pb, err := a.readAt(8, int64(a.Header.PathPtrPos)+8*int64(idx))
	if err != nil {
		return nil, err
	}
	off := int64(binary.LittleEndian.Uint64(pb))
	return a.entryAtOffset(idx, off)
}

func (a *Archive) entryAtOffset(idx uint32, off int64) (*Entry, error) {
	// Dirents are small; read a chunk and grow if path/title don't fit.
	n := 512
	for {
		b, err := a.readAt(n, off)
		if err != nil && n >= 64 {
			// may be near EOF; retry with what we can read
			rem := a.size - off
			if rem <= 0 {
				return nil, err
			}
			b, err = a.readAt(int(rem), off)
			if err != nil {
				return nil, err
			}
		}
		e, ok := parseDirent(a, idx, b)
		if ok {
			return e, nil
		}
		if n > 1<<20 {
			return nil, errors.New("zim: malformed dirent")
		}
		n *= 4
	}
}

func parseDirent(a *Archive, idx uint32, b []byte) (*Entry, bool) {
	le := binary.LittleEndian
	if len(b) < 12 {
		return nil, false
	}
	e := &Entry{a: a, Index: idx}
	e.Mime = le.Uint16(b[0:])
	paramLen := int(b[2])
	e.Namespace = b[3]
	var rest []byte
	switch e.Mime {
	case mimeRedirect:
		e.redirect = le.Uint32(b[8:])
		rest = b[12:]
	case mimeLinkTarget, mimeDeleted:
		rest = b[8:]
	default:
		if len(b) < 16 {
			return nil, false
		}
		e.cluster = le.Uint32(b[8:])
		e.blob = le.Uint32(b[12:])
		rest = b[16:]
	}
	i := bytes.IndexByte(rest, 0)
	if i < 0 {
		return nil, false
	}
	e.Path = string(rest[:i])
	rest = rest[i+1:]
	j := bytes.IndexByte(rest, 0)
	if j < 0 || len(rest) < j+1+paramLen {
		return nil, false
	}
	e.title = string(rest[:j])
	return e, true
}

// Resolve follows redirects (up to a sane limit) and returns the final entry.
func (e *Entry) Resolve() (*Entry, error) {
	cur := e
	for i := 0; i < 32 && cur.IsRedirect(); i++ {
		n, err := cur.a.EntryAt(cur.redirect)
		if err != nil {
			return nil, err
		}
		cur = n
	}
	if cur.IsRedirect() {
		return nil, errors.New("zim: redirect loop")
	}
	return cur, nil
}

// Content returns the entry's blob data (after resolving redirects).
func (e *Entry) Content() ([]byte, error) {
	r, err := e.Resolve()
	if err != nil {
		return nil, err
	}
	if r.Mime == mimeLinkTarget || r.Mime == mimeDeleted {
		return nil, errors.New("zim: entry has no content")
	}
	return r.a.blob(r.cluster, r.blob)
}

func compareKey(ns byte, path string, ens byte, epath string) int {
	if ns != ens {
		if ns < ens {
			return -1
		}
		return 1
	}
	return strings.Compare(path, epath)
}

// Find looks up an entry by namespace and path using binary search.
func (a *Archive) Find(ns byte, path string) (*Entry, error) {
	lo, hi := 0, int(a.Header.EntryCount)
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		e, err := a.EntryAt(uint32(mid))
		if err != nil {
			return nil, err
		}
		c := compareKey(ns, path, e.Namespace, e.Path)
		if c == 0 {
			return e, nil
		}
		if c < 0 {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return nil, ErrNotFound
}

// ContentNamespace is the namespace holding articles.
func (a *Archive) ContentNamespace() byte {
	if a.NewNamespaceScheme {
		return 'C'
	}
	return 'A'
}

// FindContent looks up an article/resource path. It accepts paths with or
// without a namespace prefix ("A/Foo", "C/Foo", "Foo").
func (a *Archive) FindContent(path string) (*Entry, error) {
	if len(path) > 2 && path[1] == '/' {
		if e, err := a.Find(path[0], path[2:]); err == nil {
			return e, nil
		}
		if a.NewNamespaceScheme {
			if e, err := a.Find('C', path[2:]); err == nil {
				return e, nil
			}
		}
	}
	if e, err := a.Find(a.ContentNamespace(), path); err == nil {
		return e, nil
	}
	if !a.NewNamespaceScheme {
		for _, ns := range []byte{'I', '-'} {
			if e, err := a.Find(ns, path); err == nil {
				return e, nil
			}
		}
	}
	return nil, ErrNotFound
}

// MainPage returns the main (home) page entry.
func (a *Archive) MainPage() (*Entry, error) {
	if a.Header.MainPage != 0xffffffff {
		return a.EntryAt(a.Header.MainPage)
	}
	if e, err := a.Find('W', "mainPage"); err == nil {
		return e, nil
	}
	return nil, ErrNotFound
}

// IsMainPage reports whether e (or its redirect target) is the main page.
func (a *Archive) IsMainPage(e *Entry) bool {
	m, err := a.MainPage()
	if err != nil {
		return false
	}
	if m, err = m.Resolve(); err != nil {
		return false
	}
	r, err := e.Resolve()
	return err == nil && r.Index == m.Index
}

// Metadata returns a metadata value such as "Title", "Language", "Description".
func (a *Archive) Metadata(key string) string {
	e, err := a.Find('M', key)
	if err != nil {
		return ""
	}
	b, err := e.Content()
	if err != nil {
		return ""
	}
	return string(b)
}

// IsArticle reports whether the entry is a user-facing HTML article.
func (e *Entry) IsArticle() bool {
	if e.Namespace != e.a.ContentNamespace() {
		return false
	}
	if e.IsRedirect() {
		return true
	}
	return strings.HasPrefix(e.MimeType(), "text/html")
}
