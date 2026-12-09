package zim

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// These tests run against real archives when available. Point ZIM_TEST_FILE
// at a .zim file, or keep archives in ../../zim relative to this package.
func testArchive(t *testing.T) *Archive {
	t.Helper()
	f := os.Getenv("ZIM_TEST_FILE")
	if f == "" {
		m, _ := filepath.Glob("../../zim/*.zim")
		if len(m) == 0 {
			t.Skip("no ZIM archive available (set ZIM_TEST_FILE)")
		}
		f = m[0]
	}
	a, err := Open(f)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	return a
}

func TestOpenAndMainPage(t *testing.T) {
	a := testArchive(t)
	if a.Header.EntryCount == 0 || a.Header.ClusterCount == 0 {
		t.Fatalf("bad header %+v", a.Header)
	}
	m, err := a.MainPage()
	if err != nil {
		t.Fatal(err)
	}
	b, err := m.Content()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ToLower(string(b[:min(len(b), 4096)])), "<html") {
		t.Errorf("main page doesn't look like HTML")
	}
	if a.Metadata("Title") == "" {
		t.Error("no Title metadata")
	}
}

func TestSearchAndFind(t *testing.T) {
	a := testArchive(t)
	e, err := a.RandomArticle()
	if err != nil {
		t.Fatal(err)
	}
	title := e.Title()
	res, err := a.SearchTitles(title, 50)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range res {
		if r.Index == e.Index {
			found = true
		}
		if !strings.HasPrefix(strings.ToLower(r.Title()), strings.ToLower(title[:1])) {
			t.Errorf("result %q doesn't match prefix of %q", r.Title(), title)
		}
	}
	if !found {
		t.Errorf("searching %q didn't return the article itself", title)
	}
	f, err := a.FindContent(e.Path)
	if err != nil || f.Index != e.Index {
		t.Errorf("FindContent(%q) = %v, %v", e.Path, f, err)
	}
	if _, err := a.FindContent("This_page_does_not_exist_zz9"); err != ErrNotFound {
		t.Errorf("expected ErrNotFound, got %v", err)
	}
}

func TestCaseVariants(t *testing.T) {
	v := caseVariants("new york city")
	want := map[string]bool{"new york city": true, "New york city": true, "New York City": true}
	for _, s := range v {
		delete(want, s)
	}
	if len(want) != 0 {
		t.Errorf("missing variants %v in %v", want, v)
	}
}

func TestTitleWords(t *testing.T) {
	got := strings.Join(TitleWords("Karel Čapek (1890–1938), Straße & Łódź O'Brien", nil), "|")
	if want := "karel|capek|1890|1938|strasse|lodz|o|brien"; got != want {
		t.Errorf("TitleWords = %q, want %q", got, want)
	}
	if s, ok := matchScore([]string{"karel", "cap"}, []string{"karel", "capek"}); !ok || s != 3 {
		t.Errorf("matchScore = %d %v", s, ok)
	}
	if _, ok := matchScore([]string{"karel", "x"}, []string{"karel", "capek"}); ok {
		t.Error("non-matching word accepted")
	}
	if !isMetaTitle("Category:Physics") || isMetaTitle("Star Wars: Episode I") {
		t.Error("isMetaTitle")
	}
}

func TestWordIndex(t *testing.T) {
	a := testArchive(t)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	if err := a.BuildWordIndex(nil); err != nil {
		t.Fatal(err)
	}
	if ok, err := a.LoadWordIndex(); !ok || err != nil {
		t.Fatalf("LoadWordIndex = %v, %v", ok, err)
	}
	res, err := a.Search("torvalds", 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range res {
		if strings.Contains(e.Title(), "Linus") {
			return
		}
	}
	t.Errorf("no Linus Torvalds among %d results", len(res))
}
