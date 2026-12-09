package zim

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"math/bits"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// A word index is a sidecar file that maps every word of every article title
// (lower-cased, without diacritics) to the articles containing it. It lets
// "torvalds" find "Linus Torvalds", which the title-ordered list in the ZIM
// itself cannot do. It is built once per archive (keyed by the ZIM UUID).
//
// File layout (little endian):
//
//	magic[8] uuid[16] nWords u32 nPostings u32
//	wordOff [nWords+1]u32   byte offsets into the word blob
//	postOff [nWords+1]u32   offsets into postings
//	word blob               sorted words, concatenated
//	postings [nPostings]u32 entry indexes; per word, best first (see badness)
const widxMagic = "ZRWIDX03"

const widxHeader = 8 + 16 + 4 + 4

// WordIndex is an opened word index. It is safe for concurrent use.
type WordIndex struct {
	a                       *Archive
	f                       *os.File
	nWords                  int
	wordOff, postOff, words int64
	postings                int64
}

// WordIndexPath returns where the word index for this archive is cached.
func (a *Archive) WordIndexPath() (string, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "zimreader", hex.EncodeToString(a.Header.UUID[:])+".words"), nil
}

// OpenWordIndex opens the cached word index, or returns an error satisfying
// errors.Is(err, os.ErrNotExist) if it hasn't been built yet.
func (a *Archive) OpenWordIndex() (*WordIndex, error) {
	p, err := a.WordIndexPath()
	if err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	var h [widxHeader]byte
	if _, err := io.ReadFull(f, h[:]); err != nil || string(h[:8]) != widxMagic || !bytes.Equal(h[8:24], a.Header.UUID[:]) {
		f.Close()
		return nil, fmt.Errorf("zim: %s: stale or corrupt word index: %w", p, os.ErrNotExist)
	}
	n := int(binary.LittleEndian.Uint32(h[24:]))
	w := &WordIndex{a: a, f: f, nWords: n}
	w.wordOff = widxHeader
	w.postOff = w.wordOff + 4*int64(n+1)
	w.words = w.postOff + 4*int64(n+1)
	blobLen, err := w.u32(w.wordOff, n)
	if err != nil {
		f.Close()
		return nil, err
	}
	w.postings = w.words + int64(blobLen)
	return w, nil
}

func (w *WordIndex) Close() error { return w.f.Close() }

func (w *WordIndex) u32(base int64, i int) (uint32, error) {
	var b [4]byte
	if _, err := w.f.ReadAt(b[:], base+4*int64(i)); err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint32(b[:]), nil
}

func (w *WordIndex) word(i int) (string, error) {
	var b [8]byte
	if _, err := w.f.ReadAt(b[:], w.wordOff+4*int64(i)); err != nil {
		return "", err
	}
	lo, hi := binary.LittleEndian.Uint32(b[:]), binary.LittleEndian.Uint32(b[4:])
	s := make([]byte, hi-lo)
	if _, err := w.f.ReadAt(s, w.words+int64(lo)); err != nil {
		return "", err
	}
	return string(s), nil
}

// wordRange returns the words [lo,hi) starting with prefix and the
// corresponding postings range.
func (w *WordIndex) wordRange(prefix string) (lo, hi int, plo, phi uint32, err error) {
	var ferr error
	get := func(i int) string {
		s, err := w.word(i)
		if err != nil {
			ferr = err
		}
		return s
	}
	lo = searchInts(0, w.nWords, func(i int) bool { return get(i) >= prefix })
	hi = searchInts(lo, w.nWords, func(i int) bool { return !strings.HasPrefix(get(i), prefix) })
	if ferr != nil {
		return 0, 0, 0, 0, ferr
	}
	if plo, err = w.u32(w.postOff, lo); err != nil {
		return
	}
	phi, err = w.u32(w.postOff, hi)
	return
}

func (w *WordIndex) readPostings(lo, hi uint32) ([]uint32, error) {
	b := make([]byte, 4*int(hi-lo))
	if _, err := w.f.ReadAt(b, w.postings+4*int64(lo)); err != nil {
		return nil, err
	}
	out := make([]uint32, hi-lo)
	for i := range out {
		out[i] = binary.LittleEndian.Uint32(b[4*i:])
	}
	return out, nil
}

const (
	maxPostingsRead = 1 << 21 // per query word
	maxVerify       = 4000    // titles fetched for ranking
)

// Search returns up to limit articles whose title contains every query word
// (each matched as a word prefix, ignoring case and diacritics). Titles where
// the words match exactly, and shorter titles, rank first.
func (w *WordIndex) Search(query string, limit int) ([]*Entry, error) {
	toks := dedupe(TitleWords(query, nil))
	if len(toks) == 0 || limit <= 0 {
		return nil, nil
	}
	type tokRange struct {
		tok          string
		exact        bool // the first word in range equals tok
		plo, pex, ph uint32
	}
	rs := make([]tokRange, len(toks))
	for i, t := range toks {
		lo, hi, plo, phi, err := w.wordRange(t)
		if err != nil {
			return nil, err
		}
		if lo == hi {
			return nil, nil // some word matches nothing
		}
		r := tokRange{tok: t, plo: plo, pex: plo, ph: phi}
		if s, _ := w.word(lo); s == t {
			r.exact = true
			r.pex, _ = w.u32(w.postOff, lo+1)
		}
		rs[i] = r
	}
	slices.SortFunc(rs, func(a, b tokRange) int { return int(a.ph-a.plo) - int(b.ph-b.plo) })

	// Candidates from the rarest word: postings of the exact word first (they
	// are ordered best article first), then those of longer words.
	first := rs[0]
	end := min(first.ph, first.plo+maxPostingsRead)
	cand, err := w.readPostings(first.plo, end)
	if err != nil {
		return nil, err
	}
	// Narrow by the other words while their posting lists are cheap to read.
	for _, r := range rs[1:] {
		if r.ph-r.plo > maxPostingsRead || len(cand) == 0 {
			break
		}
		ps, err := w.readPostings(r.plo, r.ph)
		if err != nil {
			return nil, err
		}
		set := make(map[uint32]struct{}, len(ps))
		for _, p := range ps {
			set[p] = struct{}{}
		}
		cand = slices.DeleteFunc(cand, func(c uint32) bool { _, ok := set[c]; return !ok })
	}

	type hit struct {
		e     *Entry
		score int
	}
	var hits []hit
	seen := make(map[uint32]bool)
	var buf []string
	for _, idx := range cand {
		if len(seen) >= maxVerify {
			break
		}
		if seen[idx] {
			continue
		}
		seen[idx] = true
		e, err := w.a.EntryAt(idx)
		if err != nil {
			return nil, err
		}
		buf = TitleWords(e.Title(), buf[:0])
		score, ok := matchScore(toks, buf)
		if !ok {
			continue
		}
		hits = append(hits, hit{e, score}) // ties keep posting order
	}
	slices.SortStableFunc(hits, func(a, b hit) int { return b.score - a.score })
	out := make([]*Entry, 0, min(limit, len(hits)))
	for _, h := range hits[:min(limit, len(hits))] {
		out = append(out, h.e)
	}
	return out, nil
}

// matchScore checks that every query token prefixes some title word and
// scores exact word matches, and matches in query order, higher.
func matchScore(toks, words []string) (int, bool) {
	score, exact := 0, true
	for _, t := range toks {
		best := -1
		for _, w := range words {
			if w == t {
				best = 2
				break
			}
			if strings.HasPrefix(w, t) {
				best = 1
			}
		}
		if best < 0 {
			return 0, false
		}
		score += best
		exact = exact && best == 2
	}
	// bonus when the title is exactly the query words
	if exact && len(words) == len(toks) {
		score++
	}
	return score, true
}

func dedupe(s []string) []string {
	out := s[:0]
	for i, t := range s {
		if !slices.Contains(s[:i], t) {
			out = append(out, t)
		}
	}
	return out
}

// badness orders a word's postings: short titles and articles many
// redirects point to come first.
func badness(titleLen, redirects int) uint8 {
	if titleLen == 255 {
		return 255
	}
	pop := bits.Len(uint(redirects)) // ~log2(1+n)
	return uint8(max(0, min(255, titleLen+60-10*pop)))
}

// isMetaTitle reports titles like "Category:Physics" (a prefix without
// spaces, followed by a colon and no space).
func isMetaTitle(t string) bool {
	i := strings.IndexByte(t, ':')
	return i > 0 && i+1 < len(t) && t[i+1] != ' ' && !strings.ContainsRune(t[:i], ' ')
}

// foldMap handles letters that don't decompose into base + combining mark.
var foldMap = map[rune]string{
	'ß': "ss", 'æ': "ae", 'œ': "oe", 'ø': "o", 'ł': "l", 'đ': "d", 'ð': "d",
	'þ': "th", 'ı': "i", 'ħ': "h", 'ŋ': "n",
}

// TitleWords splits s into lower-case words with diacritics removed,
// appending to buf.
func TitleWords(s string, buf []string) []string {
	ascii := true
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			ascii = false
			break
		}
	}
	if !ascii {
		s = norm.NFD.String(s)
	}
	var b strings.Builder
	flush := func() {
		if b.Len() > 0 {
			buf = append(buf, b.String())
			b.Reset()
		}
	}
	for _, r := range s {
		switch {
		case r < utf8.RuneSelf:
			if 'A' <= r && r <= 'Z' {
				b.WriteByte(byte(r + 32))
			} else if 'a' <= r && r <= 'z' || '0' <= r && r <= '9' {
				b.WriteByte(byte(r))
			} else {
				flush()
			}
		case unicode.Is(unicode.Mn, r):
			// combining mark: drop
		case unicode.IsLetter(r) || unicode.IsNumber(r):
			r = unicode.ToLower(r)
			if f, ok := foldMap[r]; ok {
				b.WriteString(f)
			} else {
				b.WriteRune(r)
			}
		default:
			flush()
		}
	}
	flush()
	return buf
}

// scanEntries calls fn for every entry in path order, reading the pointer
// list and dirents in large sequential chunks (much faster than EntryAt).
func (a *Archive) scanEntries(fn func(e *Entry) error) error {
	const ptrChunk = 1 << 16
	ptrs := make([]byte, 8*ptrChunk)
	win := make([]byte, 0, 1<<20)
	var winOff int64 = -1
	n := a.Header.EntryCount
	for base := uint32(0); base < n; base += ptrChunk {
		cnt := min(ptrChunk, n-base)
		pb := ptrs[:8*cnt]
		if _, err := a.f.ReadAt(pb, int64(a.Header.PathPtrPos)+8*int64(base)); err != nil {
			return err
		}
		for i := uint32(0); i < cnt; i++ {
			off := int64(binary.LittleEndian.Uint64(pb[8*i:]))
			idx := base + i
			var e *Entry
			ok := false
			if winOff >= 0 && off >= winOff && off < winOff+int64(len(win)) {
				e, ok = parseDirent(a, idx, win[off-winOff:])
			}
			if !ok {
				// refill the window starting at this dirent
				m, err := a.f.ReadAt(win[:cap(win)], off)
				if err != nil && err != io.EOF {
					return err
				}
				win, winOff = win[:m], off
				if e, ok = parseDirent(a, idx, win); !ok {
					var err error
					if e, err = a.entryAtOffset(idx, off); err != nil {
						return err
					}
				}
			}
			if err := fn(e); err != nil {
				return err
			}
		}
	}
	return nil
}

// BuildWordIndex builds the word index and stores it in the cache directory.
// progress (may be nil) is called with done/total entry counts.
func (a *Archive) BuildWordIndex(progress func(done, total int)) error {
	// The build holds large slices briefly; keep the GC from doubling them.
	defer debug.SetGCPercent(debug.SetGCPercent(20))
	defer debug.FreeOSMemory()
	t, err := a.titles()
	if err != nil {
		return err
	}
	// Articles = entries in the title index.
	isArticle := make([]uint64, (a.Header.EntryCount+63)/64)
	{
		chunk := make([]byte, 4<<16)
		for i := 0; i < t.len(); i += 1 << 16 {
			c := min(1<<16, t.len()-i)
			if _, err := t.r.ReadAt(chunk[:4*c], int64(t.lo+i)*4); err != nil {
				return err
			}
			for j := range c {
				idx := binary.LittleEndian.Uint32(chunk[4*j:])
				if idx < a.Header.EntryCount {
					isArticle[idx/64] |= 1 << (idx % 64)
				}
			}
		}
	}

	vocab := make(map[string]uint32)
	var words []string
	// Each posting is packed as word<<40 | badness<<32 | entry, so a single
	// in-place sort orders them by word, then best article first. During the
	// scan the badness byte holds the title length.
	posts := make([]uint64, 0, min(t.len()*3, math.MaxInt32/8)) // capped for 32-bit builds
	// Redirects pointing at an article: a decent popularity signal (famous
	// people collect many alternative spellings and names).
	redirects := make([]uint8, a.Header.EntryCount)
	contentNS := a.ContentNamespace()
	var buf []string
	total := int(a.Header.EntryCount)
	err = a.scanEntries(func(e *Entry) error {
		if progress != nil && e.Index%(1<<16) == 0 {
			progress(int(e.Index), total)
		}
		if e.IsRedirect() {
			if e.Namespace == contentNS && e.redirect < uint32(len(redirects)) && redirects[e.redirect] < 255 {
				redirects[e.redirect]++
			}
			return nil
		}
		if isArticle[e.Index/64]&(1<<(e.Index%64)) == 0 {
			return nil
		}
		title := e.Title()
		buf = dedupe(TitleWords(title, buf[:0]))
		for _, wd := range buf {
			id, ok := vocab[wd]
			if !ok {
				id = uint32(len(words))
				vocab[wd] = id
				words = append(words, wd)
			}
			l := min(len(title), 255)
			if isMetaTitle(title) {
				l = 255 // "Category:…", "Portal:…" go last
			}
			posts = append(posts, uint64(id)<<40|uint64(l)<<32|uint64(e.Index))
		}
		return nil
	})
	if err != nil {
		return err
	}
	vocab = nil
	if len(words) >= 1<<24 || uint64(len(posts)) > math.MaxUint32 {
		return errors.New("zim: too many title words to index")
	}

	// rank[id] = position of the word in sorted order
	order := make([]uint32, len(words))
	for i := range order {
		order[i] = uint32(i)
	}
	slices.SortFunc(order, func(x, y uint32) int { return strings.Compare(words[x], words[y]) })
	rank := make([]uint32, len(words))
	for r, id := range order {
		rank[id] = uint32(r)
	}
	postOff := make([]uint32, len(words)+1)
	for i, v := range posts {
		r := rank[v>>40]
		idx := uint32(v)
		posts[i] = uint64(r)<<40 | uint64(badness(int(v>>32&255), int(redirects[idx])))<<32 | uint64(idx)
		postOff[r+1]++
	}
	rank, redirects = nil, nil
	for i := 1; i < len(postOff); i++ {
		postOff[i] += postOff[i-1]
	}
	slices.Sort(posts)

	p, err := a.WordIndexPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(p), ".words-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	bw := bufio.NewWriterSize(f, 1<<20)
	le := binary.LittleEndian
	var hdr [widxHeader]byte
	copy(hdr[:], widxMagic)
	copy(hdr[8:], a.Header.UUID[:])
	le.PutUint32(hdr[24:], uint32(len(words)))
	le.PutUint32(hdr[28:], uint32(len(posts)))
	bw.Write(hdr[:])
	var off uint32
	put := func(v uint32) { bw.Write(le.AppendUint32(nil, v)) }
	put(0)
	for _, id := range order {
		off += uint32(len(words[id]))
		put(off)
	}
	for _, v := range postOff {
		put(v)
	}
	for _, id := range order {
		bw.WriteString(words[id])
	}
	for _, v := range posts {
		put(uint32(v))
	}
	if err := bw.Flush(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if progress != nil {
		progress(total, total)
	}
	return os.Rename(f.Name(), p)
}

// LoadWordIndex opens the cached word index for use by Search. It returns
// false (and no error) if the index hasn't been built yet.
func (a *Archive) LoadWordIndex() (bool, error) {
	if a.wordIdx.Load() != nil {
		return true, nil
	}
	w, err := a.OpenWordIndex()
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !a.wordIdx.CompareAndSwap(nil, w) {
		w.Close()
	}
	return true, nil
}

// HasWordIndex reports whether Search can match words inside titles.
func (a *Archive) HasWordIndex() bool { return a.wordIdx.Load() != nil }

// Search finds articles by title: titles starting with the query come first,
// then (if the word index is loaded) titles containing all query words.
func (a *Archive) Search(query string, limit int) ([]*Entry, error) {
	pre, err := a.SearchTitles(query, limit)
	w := a.wordIdx.Load()
	if w == nil || err != nil {
		return pre, err
	}
	words, err := w.Search(query, limit)
	if err != nil {
		return pre, err
	}
	const keepPrefix = 3
	out := make([]*Entry, 0, limit)
	seen := map[uint32]bool{}
	add := func(e *Entry) {
		key := e.Index
		if e.IsRedirect() {
			if t, err := e.Resolve(); err == nil {
				key = t.Index
			}
		}
		if !seen[key] && len(out) < limit {
			seen[key] = true
			out = append(out, e)
		}
	}
	for _, e := range pre[:min(keepPrefix, len(pre))] {
		add(e)
	}
	for _, e := range words {
		add(e)
	}
	for _, e := range pre[min(keepPrefix, len(pre)):] {
		add(e)
	}
	return out, nil
}
