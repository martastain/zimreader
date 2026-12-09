package zim

import (
	"bytes"
	"container/list"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/klauspost/compress/zstd"
	"github.com/ulikunitz/xz"
)

const (
	compNone1 = 0
	compNone  = 1
	compZlib  = 2
	compBzip2 = 3
	compXZ    = 4
	compZstd  = 5
)

// cluster holds a decompressed cluster.
type cluster struct {
	data    []byte
	offsets []uint64 // len = blobCount+1, relative to data start
}

func (c *cluster) blob(i uint32) ([]byte, error) {
	if int(i)+1 >= len(c.offsets) {
		return nil, fmt.Errorf("zim: blob %d out of range", i)
	}
	s, e := c.offsets[i], c.offsets[i+1]
	if s > e || e > uint64(len(c.data)) {
		return nil, errors.New("zim: corrupt blob offsets")
	}
	return c.data[s:e], nil
}

func parseOffsets(data []byte, extended bool) ([]uint64, error) {
	w := 4
	if extended {
		w = 8
	}
	rd := func(i int) uint64 {
		if extended {
			return binary.LittleEndian.Uint64(data[i*w:])
		}
		return uint64(binary.LittleEndian.Uint32(data[i*w:]))
	}
	if len(data) < w {
		return nil, errors.New("zim: short cluster")
	}
	first := rd(0)
	n := int(first) / w
	if n <= 0 || n*w > len(data) {
		return nil, errors.New("zim: corrupt cluster")
	}
	offs := make([]uint64, n)
	for i := range offs {
		offs[i] = rd(i)
	}
	return offs, nil
}

func (a *Archive) clusterBounds(idx uint32) (start, end int64, err error) {
	if idx >= a.Header.ClusterCount {
		return 0, 0, fmt.Errorf("zim: cluster %d out of range", idx)
	}
	b, err := a.readAt(16, int64(a.Header.ClusterPtrPos)+8*int64(idx))
	if err != nil {
		// last pointer may be at end of table; read just 8 bytes
		b, err = a.readAt(8, int64(a.Header.ClusterPtrPos)+8*int64(idx))
		if err != nil {
			return 0, 0, err
		}
	}
	start = int64(binary.LittleEndian.Uint64(b))
	if idx+1 < a.Header.ClusterCount {
		end = int64(binary.LittleEndian.Uint64(b[8:]))
	} else {
		end = int64(a.Header.ChecksumPos)
		if end <= start {
			end = a.size
		}
	}
	return start, end, nil
}

// blob returns the contents of blob b in cluster c.
func (a *Archive) blob(c, b uint32) ([]byte, error) {
	if cl, ok := a.cache.get(c); ok {
		return cl.blob(b)
	}
	start, end, err := a.clusterBounds(c)
	if err != nil {
		return nil, err
	}
	info, err := a.readAt(1, start)
	if err != nil {
		return nil, err
	}
	comp := info[0] & 0x0f
	extended := info[0]&0x10 != 0

	if comp == compNone || comp == compNone1 {
		// Uncompressed: read only what we need straight from the file.
		return a.uncompressedBlob(start+1, extended, b)
	}

	raw := io.NewSectionReader(a.f, start+1, end-start-1)
	var data []byte
	switch comp {
	case compZstd:
		dec, err := zstd.NewReader(raw, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(1<<31))
		if err != nil {
			return nil, err
		}
		data, err = io.ReadAll(dec)
		dec.Close()
		if err != nil {
			return nil, fmt.Errorf("zim: zstd: %w", err)
		}
	case compXZ:
		r, err := xz.NewReader(raw)
		if err != nil {
			return nil, err
		}
		data, err = io.ReadAll(r)
		if err != nil {
			return nil, fmt.Errorf("zim: xz: %w", err)
		}
	default:
		return nil, fmt.Errorf("zim: unsupported cluster compression %d", comp)
	}
	offs, err := parseOffsets(data, extended)
	if err != nil {
		return nil, err
	}
	cl := &cluster{data: data, offsets: offs}
	a.cache.put(c, cl)
	return cl.blob(b)
}

func (a *Archive) uncompressedBlob(base int64, extended bool, b uint32) ([]byte, error) {
	w := int64(4)
	if extended {
		w = 8
	}
	hdr, err := a.readAt(int(2*w), base+int64(b)*w)
	if err != nil {
		return nil, err
	}
	var s, e uint64
	if extended {
		s, e = binary.LittleEndian.Uint64(hdr), binary.LittleEndian.Uint64(hdr[8:])
	} else {
		s, e = uint64(binary.LittleEndian.Uint32(hdr)), uint64(binary.LittleEndian.Uint32(hdr[4:]))
	}
	if e < s || e-s > 1<<32 {
		return nil, errors.New("zim: corrupt uncompressed cluster")
	}
	return a.readAt(int(e-s), base+int64(s))
}

// blobRange returns a ReaderAt over a blob and its size, without
// materialising it when the cluster is uncompressed (used for big indexes).
func (a *Archive) blobRange(c, b uint32) (io.ReaderAt, int64, error) {
	start, _, err := a.clusterBounds(c)
	if err != nil {
		return nil, 0, err
	}
	info, err := a.readAt(1, start)
	if err != nil {
		return nil, 0, err
	}
	comp := info[0] & 0x0f
	extended := info[0]&0x10 != 0
	if comp == compNone || comp == compNone1 {
		base := start + 1
		w := int64(4)
		if extended {
			w = 8
		}
		hdr, err := a.readAt(int(2*w), base+int64(b)*w)
		if err != nil {
			return nil, 0, err
		}
		var s, e uint64
		if extended {
			s, e = binary.LittleEndian.Uint64(hdr), binary.LittleEndian.Uint64(hdr[8:])
		} else {
			s, e = uint64(binary.LittleEndian.Uint32(hdr)), uint64(binary.LittleEndian.Uint32(hdr[4:]))
		}
		return io.NewSectionReader(a.f, base+int64(s), int64(e-s)), int64(e - s), nil
	}
	data, err := a.blob(c, b)
	if err != nil {
		return nil, 0, err
	}
	return bytes.NewReader(data), int64(len(data)), nil
}

// --- small LRU cache of decompressed clusters ---

type clusterCache struct {
	mu    sync.Mutex
	max   int
	ll    *list.List
	items map[uint32]*list.Element
}

type cacheItem struct {
	key uint32
	c   *cluster
}

func newClusterCache(max int) *clusterCache {
	return &clusterCache{max: max, ll: list.New(), items: map[uint32]*list.Element{}}
}

func (cc *clusterCache) get(k uint32) (*cluster, bool) {
	cc.mu.Lock()
	defer cc.mu.Unlock()
	if el, ok := cc.items[k]; ok {
		cc.ll.MoveToFront(el)
		return el.Value.(*cacheItem).c, true
	}
	return nil, false
}

func (cc *clusterCache) put(k uint32, c *cluster) {
	cc.mu.Lock()
	defer cc.mu.Unlock()
	if el, ok := cc.items[k]; ok {
		cc.ll.MoveToFront(el)
		el.Value.(*cacheItem).c = c
		return
	}
	cc.items[k] = cc.ll.PushFront(&cacheItem{k, c})
	for cc.ll.Len() > cc.max {
		el := cc.ll.Back()
		cc.ll.Remove(el)
		delete(cc.items, el.Value.(*cacheItem).key)
	}
}
