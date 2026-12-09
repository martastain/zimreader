package zim

import (
	"encoding/binary"
	"errors"
	"io"
	"math/rand/v2"
	"strings"
	"unicode"
	"unicode/utf8"
)

// titleIndex is a list of entry indexes sorted by title.
type titleIndex struct {
	r io.ReaderAt
	n int
	// legacy: list spans all namespaces; restrict to [lo,hi) of content ns
	lo, hi int
}

func (t *titleIndex) at(i int) (uint32, error) {
	var b [4]byte
	if _, err := t.r.ReadAt(b[:], int64(t.lo+i)*4); err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint32(b[:]), nil
}

func (t *titleIndex) len() int { return t.hi - t.lo }

func (a *Archive) titles() (*titleIndex, error) {
	a.titleOnce.Do(func() {
		a.titleIdx, a.titleIdxErr = a.loadTitleIndex()
	})
	return a.titleIdx, a.titleIdxErr
}

func (a *Archive) loadTitleIndex() (*titleIndex, error) {
	for _, p := range []string{"listing/titleOrdered/v1", "listing/titleOrdered/v0"} {
		e, err := a.Find('X', p)
		if err != nil {
			continue
		}
		if e, err = e.Resolve(); err != nil {
			continue
		}
		r, size, err := a.blobRange(e.cluster, e.blob)
		if err != nil {
			continue
		}
		n := int(size / 4)
		return &titleIndex{r: r, n: n, lo: 0, hi: n}, nil
	}
	if a.Header.TitlePtrPos != 0 && a.Header.TitlePtrPos != ^uint64(0) {
		n := int(a.Header.EntryCount)
		t := &titleIndex{r: io.NewSectionReader(a.f, int64(a.Header.TitlePtrPos), int64(n)*4), n: n, lo: 0, hi: n}
		// Legacy list is sorted by (namespace, title): narrow to content ns.
		ns := a.ContentNamespace()
		nsOf := func(i int) byte {
			idx, _ := t.at(i)
			e, err := a.EntryAt(idx)
			if err != nil {
				return 0
			}
			return e.Namespace
		}
		lo := searchInts(0, n, func(i int) bool { return nsOf(i) >= ns })
		hi := searchInts(lo, n, func(i int) bool { return nsOf(i) > ns })
		t.lo, t.hi = lo, hi
		return t, nil
	}
	return nil, errors.New("zim: archive has no title index")
}

func searchInts(lo, hi int, f func(int) bool) int {
	for lo < hi {
		m := int(uint(lo+hi) >> 1)
		if !f(m) {
			lo = m + 1
		} else {
			hi = m
		}
	}
	return lo
}

// ArticleCount returns the number of entries in the title index.
func (a *Archive) ArticleCount() int {
	t, err := a.titles()
	if err != nil {
		return 0
	}
	return t.len()
}

// SearchTitles returns up to limit articles whose title starts with the query.
// The search is case-sensitive on the index but tries several case variants
// of the query, which covers how Wikipedia titles are normally written.
func (a *Archive) SearchTitles(query string, limit int) ([]*Entry, error) {
	t, err := a.titles()
	if err != nil {
		return nil, err
	}
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil
	}
	var out []*Entry
	seen := map[uint32]bool{}
	for _, q := range caseVariants(query) {
		res, err := a.prefixSearch(t, q, limit-len(out))
		if err != nil {
			return out, err
		}
		for _, e := range res {
			if !seen[e.Index] {
				seen[e.Index] = true
				out = append(out, e)
			}
		}
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (a *Archive) prefixSearch(t *titleIndex, q string, limit int) ([]*Entry, error) {
	if limit <= 0 {
		return nil, nil
	}
	var ferr error
	title := func(i int) string {
		idx, err := t.at(i)
		if err != nil {
			ferr = err
			return ""
		}
		e, err := a.EntryAt(idx)
		if err != nil {
			ferr = err
			return ""
		}
		return e.Title()
	}
	start := searchInts(0, t.len(), func(i int) bool { return title(i) >= q })
	if ferr != nil {
		return nil, ferr
	}
	var out []*Entry
	for i := start; i < t.len() && len(out) < limit; i++ {
		idx, err := t.at(i)
		if err != nil {
			return out, err
		}
		e, err := a.EntryAt(idx)
		if err != nil {
			return out, err
		}
		if !strings.HasPrefix(e.Title(), q) {
			break
		}
		out = append(out, e)
	}
	return out, nil
}

func caseVariants(q string) []string {
	vs := []string{q}
	add := func(s string) {
		for _, v := range vs {
			if v == s {
				return
			}
		}
		vs = append(vs, s)
	}
	add(upperFirst(q))
	// Title Case Every Word
	words := strings.Fields(q)
	for i, w := range words {
		words[i] = upperFirst(w)
	}
	add(strings.Join(words, " "))
	add(upperFirst(strings.ToLower(q)))
	add(strings.ToUpper(q))
	return vs
}

func upperFirst(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	if r == utf8.RuneError {
		return s
	}
	return string(unicode.ToUpper(r)) + s[n:]
}

// RandomArticle returns a random (non-redirect) article.
func (a *Archive) RandomArticle() (*Entry, error) {
	t, err := a.titles()
	if err != nil {
		return nil, err
	}
	if t.len() == 0 {
		return nil, ErrNotFound
	}
	for range 50 {
		idx, err := t.at(rand.IntN(t.len()))
		if err != nil {
			return nil, err
		}
		e, err := a.EntryAt(idx)
		if err != nil {
			return nil, err
		}
		if !e.IsRedirect() && e.IsArticle() {
			return e, nil
		}
	}
	return nil, ErrNotFound
}
