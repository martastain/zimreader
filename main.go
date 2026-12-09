// zimreader is a terminal reader for offline Wikipedia (ZIM) archives.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	xansi "github.com/charmbracelet/x/ansi"
	"golang.org/x/term"

	"zimreader/render"
	"zimreader/tui"
	"zimreader/zim"
)

var version = "dev"

func usage() {
	fmt.Fprintf(os.Stderr, `zimreader %s — read offline Wikipedia (ZIM files) in your terminal

Usage:
  zimreader [flags] [FILE.zim | DIR] [ARTICLE]

If no file is given, zimreader looks for *.zim files in $ZIM_PATH, the current
directory, ./zim, ../zim and ~/zim, and lets you pick one.
ARTICLE is a title or path, e.g. "Linux" or "Albert_Einstein".

Flags:
`, version)
	flag.PrintDefaults()
}

func main() {
	var (
		style    = flag.String("style", "auto", "color style: auto, plain, "+strings.Join(render.StyleNames, ", "))
		width    = flag.Int("width", 100, "maximum text width (0 = full terminal width)")
		dump     = flag.Bool("dump", false, "render ARTICLE to stdout and exit")
		markdown = flag.Bool("markdown", false, "with --dump: print converted Markdown instead of rendering")
		raw      = flag.Bool("raw", false, "with --dump: print the raw stored content (HTML)")
		search   = flag.String("search", "", "print matching titles and exit")
		index    = flag.Bool("index", false, "build the title word index (enables search by any word) and exit")
		noRefs   = flag.Bool("no-refs", false, "hide references / footnotes")
		noImages = flag.Bool("no-images", false, "hide image captions")
		random   = flag.Bool("random", false, "open a random article")
		info     = flag.Bool("info", false, "print archive metadata and exit")
		noMouse  = flag.Bool("no-mouse", false, "disable mouse support (keeps terminal text selection)")
		links    = flag.String("links", "color", "how to mark links: "+strings.Join(render.LinkStyles, ", "))
		images   = flag.String("images", "auto", "how to draw pictures: auto, kitty, sixel, blocks, none")
		showVer  = flag.Bool("version", false, "print version")
	)
	flag.Usage = usage
	flag.Parse()
	if !slices.Contains(render.LinkStyles, *links) {
		fatal(fmt.Errorf("unknown --links %q (want %s)", *links, strings.Join(render.LinkStyles, ", ")))
	}
	if *showVer {
		fmt.Println("zimreader", version)
		return
	}

	args := flag.Args()
	var file, article string
	if len(args) > 0 {
		if st, err := os.Stat(args[0]); err == nil {
			if st.IsDir() {
				files := findZims([]string{args[0]})
				if len(files) == 0 {
					fatal(fmt.Errorf("no .zim files in %s", args[0]))
				}
				file = pickOrFirst(files)
			} else {
				file = args[0]
			}
			args = args[1:]
		}
	}
	if len(args) > 0 {
		article = strings.Join(args, " ")
	}
	if file == "" {
		files := findZims(defaultDirs())
		if len(files) == 0 {
			usage()
			fatal(errors.New("no ZIM file given and none found"))
		}
		file = pickOrFirst(files)
	}
	if file == "" {
		return
	}

	a, err := zim.Open(file)
	if err != nil {
		fatal(err)
	}
	defer a.Close()

	opts := render.Options{HideRefs: *noRefs, HideImages: *noImages}
	st := *style
	if st == "auto" {
		st = "dark"
		if !term.IsTerminal(int(os.Stdout.Fd())) {
			st = "plain"
		} else if !lipgloss.HasDarkBackground() {
			st = "light"
		}
	}

	if _, err := a.LoadWordIndex(); err != nil {
		fmt.Fprintln(os.Stderr, "zimreader: word index:", err)
	}

	switch {
	case *index:
		buildIndex(a)
		return
	case *info:
		printInfo(a, file)
		return
	case *search != "":
		if !a.HasWordIndex() {
			fmt.Fprintln(os.Stderr, "(prefix matches only; run with --index once to search by any word in the title)")
		}
		res, err := a.Search(*search, 40)
		if err != nil {
			fatal(err)
		}
		for _, e := range res {
			s := e.Title()
			if e.IsRedirect() {
				if t, err := e.Resolve(); err == nil {
					s += "  →  " + t.Title()
				}
			}
			fmt.Println(s)
		}
		return
	case *dump:
		e, err := locate(a, article, *random)
		if err != nil {
			fatal(err)
		}
		e, err = e.Resolve()
		if err != nil {
			fatal(err)
		}
		src, err := e.Content()
		if err != nil {
			fatal(err)
		}
		if *raw {
			os.Stdout.Write(src)
			return
		}
		if a.IsMainPage(e) {
			opts.Title = a.Metadata("Title")
		}
		doc, err := render.Prepare(src, e.Path, opts)
		if err != nil {
			fatal(err)
		}
		if *markdown {
			fmt.Print(doc.Markdown)
			return
		}
		w := *width
		if tw, _, err := term.GetSize(int(os.Stdout.Fd())); err == nil && (w == 0 || tw < w) {
			w = tw
		}
		if w == 0 {
			w = 100
		}
		plain := st == "plain"
		if plain {
			st = "dark"
		}
		page, err := render.RenderPage(doc, w-2, st, nil)
		if err != nil {
			fatal(err)
		}
		for _, l := range page.Display(0, len(page.Lines), -1, *links, st) {
			if plain {
				l = strings.TrimRight(xansi.Strip(l), " ")
			}
			fmt.Println(l)
		}
		return
	}

	var start *zim.Entry
	if article != "" || *random {
		if start, err = locate(a, article, *random); err != nil {
			fatal(err)
		}
	}
	gfx, err := tui.DetectGraphics(*images)
	if err != nil {
		fatal(err)
	}
	if *noImages {
		gfx.Mode = tui.ImagesNone
	}
	if err := tui.Run(tui.Config{
		Archive:  a,
		File:     file,
		Start:    start,
		Style:    st,
		Links:    *links,
		MaxWidth: *width,
		Options:  opts,
		Mouse:    !*noMouse,
		Graphics: gfx,
	}); err != nil {
		fatal(err)
	}
}

// locate finds an article by path, exact title or best prefix match.
func locate(a *zim.Archive, q string, random bool) (*zim.Entry, error) {
	if random {
		return a.RandomArticle()
	}
	if q == "" {
		return a.MainPage()
	}
	for _, p := range []string{q, strings.ReplaceAll(q, " ", "_")} {
		if e, err := a.FindContent(p); err == nil {
			return e, nil
		}
	}
	res, err := a.SearchTitles(q, 10)
	if err != nil {
		return nil, err
	}
	for _, e := range res {
		if strings.EqualFold(e.Title(), q) {
			return e, nil
		}
	}
	if len(res) > 0 {
		return res[0], nil
	}
	return nil, fmt.Errorf("article %q not found", q)
}

func buildIndex(a *zim.Archive) {
	start := time.Now()
	tty := term.IsTerminal(int(os.Stderr.Fd()))
	err := a.BuildWordIndex(func(done, total int) {
		if tty {
			fmt.Fprintf(os.Stderr, "\rindexing titles… %3d%%", done*100/max(total, 1))
		}
	})
	if tty {
		fmt.Fprintln(os.Stderr)
	}
	if err != nil {
		fatal(err)
	}
	p, _ := a.WordIndexPath()
	size := int64(0)
	if st, err := os.Stat(p); err == nil {
		size = st.Size()
	}
	fmt.Fprintf(os.Stderr, "word index: %s (%.1f MB, %s)\n", p, float64(size)/1e6, time.Since(start).Round(100*time.Millisecond))
}

func printInfo(a *zim.Archive, file string) {
	fmt.Printf("File:        %s\n", file)
	for _, k := range []string{"Title", "Description", "Language", "Creator", "Publisher", "Date", "Name", "Flavour", "Tags"} {
		if v := a.Metadata(k); v != "" {
			fmt.Printf("%-12s %s\n", k+":", v)
		}
	}
	fmt.Printf("Version:     %d.%d\n", a.Header.MajorVersion, a.Header.MinorVersion)
	fmt.Printf("Entries:     %d\n", a.Header.EntryCount)
	fmt.Printf("Articles:    %d\n", a.ArticleCount())
	if m, err := a.MainPage(); err == nil {
		fmt.Printf("Main page:   %s\n", m.FullPath())
	}
}

func defaultDirs() []string {
	var dirs []string
	if p := os.Getenv("ZIM_PATH"); p != "" {
		dirs = append(dirs, filepath.SplitList(p)...)
	}
	dirs = append(dirs, ".", "zim", "../zim")
	if h, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(h, "zim"))
	}
	return dirs
}

func findZims(dirs []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, d := range dirs {
		m, _ := filepath.Glob(filepath.Join(d, "*.zim"))
		for _, f := range m {
			abs, err := filepath.Abs(f)
			if err != nil || seen[abs] {
				continue
			}
			seen[abs] = true
			out = append(out, f)
		}
	}
	sort.Strings(out)
	return out
}

func pickOrFirst(files []string) string {
	if len(files) == 1 || !term.IsTerminal(int(os.Stdin.Fd())) {
		return files[0]
	}
	f, err := tui.PickFile(files)
	if err != nil {
		fatal(err)
	}
	return f
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "zimreader:", err)
	os.Exit(1)
}
