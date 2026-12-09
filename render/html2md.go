// Package render converts Wikipedia (mwoffliner) HTML into Markdown suitable
// for glamour, and post-processes glamour output to support link selection.
package render

import (
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// Invisible (zero-width) marker characters that survive glamour rendering.
const (
	// Deprecated Unicode format characters: zero width for every width
	// library involved (go-runewidth, x/ansi) and never present in articles.
	//
	// A link is encoded as  LinkStart <index digits> LinkStart text LinkEnd
	// and an anchor as      AnchorMark <index digits> AnchorMark
	// where digits are base-4 using markDigits. Carrying the index makes the
	// mapping robust when glamour truncates or wraps table cells.
	LinkStart  = '\u206a'
	LinkEnd    = '\u206b'
	AnchorMark = '\u206c'
	// ImageMark + index + ImageMark on a line of its own reserves space for
	// Doc.Images[index]; RenderPage replaces that line with blank rows.
	ImageMark   = '\ufffa'
	linkStartS  = string(LinkStart)
	linkEndS    = string(LinkEnd)
	anchorMarkS = string(AnchorMark)
)

// Link is a navigable link in a document.
type Link struct {
	Target   string // ZIM content path (no namespace), empty for external / in-page
	Fragment string // in-page anchor id
	External string // external URL
	Text     string
}

// Anchor is a jump target in a document (heading or footnote).
type Anchor struct {
	ID    string
	Title string
	Level int // heading level (1-6), 0 for non-heading anchors
}

// Doc is a converted article.
type Doc struct {
	Title    string
	Markdown string
	Links    []Link
	Anchors  []Anchor
	Images   []Image
}

// Image is a picture shown in the article (figure thumbnails and the lead
// image of an infobox).
type Image struct {
	Src           string // ZIM path (without namespace)
	Width, Height int    // display size in CSS pixels, from the HTML
	Alt           string
}

// Options control conversion.
type Options struct {
	HideRefs   bool   // hide reference markers and the reference list
	HideImages bool   // hide image captions/placeholders
	Title      string // override the document title (e.g. for the main page)
}

type converter struct {
	opts      Options
	base      string // directory of the current article, for resolving links
	links     []Link
	anchors   []Anchor
	images    []Image
	title     string
	inLink    int
	inInfobox int
	inTable   int
	listDepth int
}

// Convert converts an article's HTML to Markdown. articlePath is the ZIM path
// of the article (without namespace) used to resolve relative links.
func Convert(src []byte, articlePath string, opts Options) (*Doc, error) {
	root, err := html.Parse(strings.NewReader(string(src)))
	if err != nil {
		return nil, err
	}
	c := &converter{opts: opts, base: path.Dir(articlePath)}
	if c.base == "." {
		c.base = ""
	}
	body := find(root, func(n *html.Node) bool { return n.DataAtom == atom.Body })
	if body == nil {
		body = root
	}
	if t := find(root, func(n *html.Node) bool { return n.DataAtom == atom.Title }); t != nil {
		c.title = strings.TrimSpace(textContent(t))
	}
	// Prefer the article content container when present.
	content := find(body, func(n *html.Node) bool { return hasClass(n, "mw-parser-output") })
	if content == nil {
		content = find(body, func(n *html.Node) bool { return attr(n, "id") == "mw-content-text" })
	}
	if h1 := find(body, func(n *html.Node) bool { return n.DataAtom == atom.H1 }); h1 != nil {
		if t := strings.TrimSpace(collapse(textContent(h1))); t != "" {
			c.title = t
		}
	}
	if opts.Title != "" {
		c.title = opts.Title
	}
	var md string
	if content != nil {
		md = c.blocks(content)
		if c.title != "" {
			md = "# " + escapeText(c.title) + "\n\n" + md
		}
	} else {
		md = c.blocks(body)
	}
	md = tidy(md)
	return &Doc{Title: c.title, Markdown: md, Links: c.links, Anchors: c.anchors, Images: c.images}, nil
}

// ---------- DOM helpers ----------

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func hasClass(n *html.Node, cls string) bool {
	if n.Type != html.ElementNode {
		return false
	}
	for _, c := range strings.Fields(attr(n, "class")) {
		if c == cls {
			return true
		}
	}
	return false
}

func hasAnyClass(n *html.Node, cls ...string) bool {
	for _, c := range cls {
		if hasClass(n, c) {
			return true
		}
	}
	return false
}

func find(n *html.Node, f func(*html.Node) bool) *html.Node {
	if f(n) {
		return n
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if r := find(c, f); r != nil {
			return r
		}
	}
	return nil
}

func findAll(n *html.Node, f func(*html.Node) bool, out *[]*html.Node, descendIntoMatch bool) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if f(c) {
			*out = append(*out, c)
			if !descendIntoMatch {
				continue
			}
		}
		findAll(c, f, out, descendIntoMatch)
	}
}

func textContent(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		}
		if n.Type == html.ElementNode && (n.DataAtom == atom.Style || n.DataAtom == atom.Script) {
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}

var wsRe = regexp.MustCompile(`[ \t\r\n\f\v\x{00a0}]+`)

func collapse(s string) string { return wsRe.ReplaceAllString(s, " ") }

// ---------- skipping ----------

var skipClasses = []string{
	"navbox", "navbox-styles", "vertical-navbox", "sidebar", "catlinks",
	"zim-footer", "mw-cite-backlink", "noprint", "mw-editsection", "metadata",
	"ambox", "mbox-small", "sistersitebox", "portalbox", "noexcerpt-hidden",
	"mw-jump-link", "printfooter", "mw-indicators", "shortdescription",
	"navigation-only", "mw-empty-elt", "ext-phonos-attribution", "authority-control",
	"toc", "mw-hidden-catlinks", "box-More_footnotes", "Z3988", "ext-phonos",
}

func (c *converter) skip(n *html.Node) bool {
	if n.Type == html.CommentNode {
		return true
	}
	if n.Type != html.ElementNode {
		return false
	}
	switch n.DataAtom {
	case atom.Script, atom.Style, atom.Link, atom.Meta, atom.Noscript, atom.Head,
		atom.Header, atom.Button, atom.Input, atom.Select, atom.Textarea, atom.Audio, atom.Video,
		atom.Source, atom.Track, atom.Iframe, atom.Object, atom.Embed, atom.Template:
		return true
	}
	if hasAnyClass(n, skipClasses...) {
		return true
	}
	if attr(n, "role") == "navigation" {
		return true
	}
	if st := strings.ReplaceAll(attr(n, "style"), " ", ""); strings.Contains(st, "display:none") {
		return true
	}
	if attr(n, "id") == "toc" {
		return true
	}
	if c.opts.HideRefs && (hasClass(n, "reference") || hasClass(n, "mw-references-wrap") ||
		hasClass(n, "reflist") || hasClass(n, "references")) {
		return true
	}
	return false
}

func isBlock(n *html.Node) bool {
	if n.Type != html.ElementNode {
		return false
	}
	switch n.DataAtom {
	case atom.P, atom.Div, atom.Section, atom.Article, atom.Main, atom.Aside, atom.Footer, atom.Nav,
		atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6,
		atom.Ul, atom.Ol, atom.Li, atom.Dl, atom.Dt, atom.Dd,
		atom.Table, atom.Tr, atom.Td, atom.Th, atom.Tbody, atom.Thead, atom.Tfoot, atom.Caption,
		atom.Blockquote, atom.Pre, atom.Figure, atom.Figcaption, atom.Hr, atom.Details, atom.Summary,
		atom.Center, atom.Form, atom.Fieldset:
		return true
	}
	return false
}

// ---------- block rendering ----------

// blockWriter accumulates block-level markdown with inline buffering.
type blockWriter struct {
	out    strings.Builder
	inline strings.Builder
}

func (w *blockWriter) flush() {
	s := strings.TrimSpace(collapseInline(w.inline.String()))
	w.inline.Reset()
	if s == "" {
		return
	}
	w.block(s)
}

func (w *blockWriter) block(s string) {
	if w.out.Len() > 0 {
		w.out.WriteString("\n\n")
	}
	w.out.WriteString(s)
}

func (w *blockWriter) String() string {
	w.flush()
	return w.out.String()
}

// collapseInline collapses whitespace in inline markdown while preserving
// explicit hard line breaks (encoded as \x00).
func collapseInline(s string) string {
	s = wsRe.ReplaceAllString(s, " ")
	s = strings.ReplaceAll(s, " \x00", "\x00")
	s = strings.ReplaceAll(s, "\x00 ", "\x00")
	s = strings.Trim(s, "\x00")
	return strings.ReplaceAll(s, "\x00", "\\\n")
}

// blocks renders children of n as markdown blocks.
func (c *converter) blocks(n *html.Node) string {
	w := &blockWriter{}
	for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
		c.node(w, ch)
	}
	return w.String()
}

func (c *converter) node(w *blockWriter, n *html.Node) {
	if c.skip(n) {
		return
	}
	if n.Type == html.TextNode {
		w.inline.WriteString(escapeText(n.Data))
		return
	}
	if n.Type != html.ElementNode {
		for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
			c.node(w, ch)
		}
		return
	}
	if !isBlock(n) && !c.isBlockish(n) {
		w.inline.WriteString(c.inline(n))
		return
	}
	switch n.DataAtom {
	case atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6:
		w.flush()
		level := int(n.Data[1] - '0')
		if level < 2 {
			level = 2
		}
		text := strings.TrimSpace(collapseInline(c.inlineChildren(n)))
		if text == "" {
			return
		}
		id := attr(n, "id")
		mark := c.addAnchor(Anchor{ID: id, Title: strings.TrimSpace(collapse(textContent(n))), Level: level})
		w.block(strings.Repeat("#", level) + " " + mark + text)
		return
	case atom.P:
		w.flush()
		w.inline.WriteString(c.inlineChildren(n))
		w.flush()
		return
	case atom.Hr:
		w.flush()
		w.block("---")
		return
	case atom.Pre:
		w.flush()
		code := strings.Trim(textContent(n), "\n")
		if strings.TrimSpace(code) == "" {
			return
		}
		fence := "```"
		for strings.Contains(code, fence) {
			fence += "`"
		}
		w.block(fence + "\n" + code + "\n" + fence)
		return
	case atom.Ul, atom.Ol:
		w.flush()
		if s := c.list(n); s != "" {
			w.block(s)
		}
		return
	case atom.Dl:
		w.flush()
		if s := c.defList(n); s != "" {
			w.block(s)
		}
		return
	case atom.Blockquote:
		w.flush()
		if s := c.blocks(n); s != "" {
			w.block(quote(s))
		}
		return
	case atom.Table:
		w.flush()
		if s := c.table(n); s != "" {
			w.block(s)
		}
		return
	case atom.Figure:
		w.flush()
		if s := c.figure(n); s != "" {
			w.block(s)
		}
		return
	}
	if n.DataAtom == atom.Div || n.DataAtom == atom.Span {
		switch {
		case hasClass(n, "hatnote") || hasClass(n, "dablink") || hasClass(n, "rellink"):
			w.flush()
			if t := strings.TrimSpace(collapseInline(c.inlineChildren(n))); t != "" {
				w.block("*" + t + "*")
			}
			return
		case hasClass(n, "thumb") || hasClass(n, "tsingle") || hasClass(n, "thumbinner"):
			w.flush()
			if s := c.figure(n); s != "" {
				w.block(s)
			}
			return
		case hasClass(n, "mwe-math-element-block") || hasClass(n, "mwe-math-element"):
			w.flush()
			if m := c.math(n); m != "" {
				w.block("    " + m)
			}
			return
		case hasClass(n, "mw-references-wrap") || hasClass(n, "reflist"):
			w.flush()
			if s := c.blocks(n); s != "" {
				w.block(s)
			}
			return
		}
	}
	// Generic block container.
	if n.DataAtom == atom.Li || n.DataAtom == atom.Dd || n.DataAtom == atom.Dt {
		// stray list items outside lists
		w.flush()
		w.inline.WriteString(c.inlineChildren(n))
		w.flush()
		return
	}
	w.flush()
	for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
		c.node(w, ch)
	}
	w.flush()
}

// isBlockish reports whether an inline element (like span) wraps block content.
func (c *converter) isBlockish(n *html.Node) bool {
	if n.DataAtom == atom.Span && hasClass(n, "mwe-math-element-block") {
		return true
	}
	if n.DataAtom != atom.Span && n.DataAtom != atom.A {
		return false
	}
	return find(n, func(x *html.Node) bool {
		return x != n && x.Type == html.ElementNode && isBlock(x) && x.DataAtom != atom.Figcaption
	}) != nil
}

func quote(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		if l == "" {
			lines[i] = ">"
		} else {
			lines[i] = "> " + l
		}
	}
	return strings.Join(lines, "\n")
}

func indent(s, first, rest string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		if i == 0 {
			lines[i] = first + l
		} else if l != "" {
			lines[i] = rest + l
		}
	}
	return strings.Join(lines, "\n")
}

func (c *converter) list(n *html.Node) string {
	ordered := n.DataAtom == atom.Ol
	isRefs := hasClass(n, "references") || hasClass(n, "mw-references")
	num := 1
	if s := attr(n, "start"); s != "" {
		if v, err := strconv.Atoi(s); err == nil {
			num = v
		}
	}
	var items []string
	c.listDepth++
	defer func() { c.listDepth-- }()
	for li := n.FirstChild; li != nil; li = li.NextSibling {
		if li.Type != html.ElementNode || c.skip(li) {
			continue
		}
		if li.DataAtom != atom.Li {
			// e.g. nested <ul> directly in <ul>
			if s := strings.TrimSpace(c.blocks(&html.Node{Type: html.ElementNode, FirstChild: li, LastChild: li})); s != "" {
				items = append(items, s)
			}
			continue
		}
		body := strings.TrimSpace(c.liBody(li))
		var marker string
		if isRefs {
			fn := attr(li, "data-mw-footnote-number")
			if fn == "" {
				fn = strconv.Itoa(num)
			}
			if id := attr(li, "id"); id != "" {
				body = c.addAnchor(Anchor{ID: id, Title: fn}) + body
			}
			if fn == strconv.Itoa(num) {
				marker = strconv.Itoa(num) + ". "
			} else {
				marker = "- " + "**" + escapeText(fn) + "** "
			}
		} else if ordered {
			marker = strconv.Itoa(num) + ". "
		} else {
			marker = "- "
		}
		num++
		if body == "" {
			continue
		}
		items = append(items, indent(body, marker, strings.Repeat(" ", utf8.RuneCountInString(marker))))
	}
	return strings.Join(items, "\n")
}

// liBody renders a list item: inline content plus nested lists/blocks.
func (c *converter) liBody(li *html.Node) string {
	w := &blockWriter{}
	for ch := li.FirstChild; ch != nil; ch = ch.NextSibling {
		c.node(w, ch)
	}
	s := w.String()
	// Within list items keep things tight: drop blank lines before nested lists.
	return regexp.MustCompile(`\n\n+(\s*(?:[-*]|\d+\.) )`).ReplaceAllString(s, "\n$1")
}

func (c *converter) defList(n *html.Node) string {
	var parts []string
	for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
		if ch.Type != html.ElementNode || c.skip(ch) {
			continue
		}
		switch ch.DataAtom {
		case atom.Dt:
			if t := strings.TrimSpace(collapseInline(c.inlineChildren(ch))); t != "" {
				parts = append(parts, "**"+t+"**")
			}
		case atom.Dd:
			if t := strings.TrimSpace(c.blocks(ch)); t != "" {
				parts = append(parts, t)
			}
		default:
			if t := strings.TrimSpace(c.blocks(ch)); t != "" {
				parts = append(parts, t)
			}
		}
	}
	return strings.Join(parts, "\n\n")
}

func (c *converter) figure(n *html.Node) string {
	if c.opts.HideImages {
		return ""
	}
	cap := find(n, func(x *html.Node) bool {
		return x.DataAtom == atom.Figcaption || hasClass(x, "thumbcaption") || hasClass(x, "gallerytext")
	})
	var text string
	if cap != nil {
		text = strings.TrimSpace(collapseInline(c.inlineChildren(cap)))
	}
	if text == "" {
		if img := find(n, func(x *html.Node) bool { return x.DataAtom == atom.Img }); img != nil {
			text = escapeText(strings.TrimSpace(attr(img, "alt")))
		}
	}
	mark := c.image(find(n, func(x *html.Node) bool { return x.DataAtom == atom.Img }))
	switch {
	case text == "":
		return mark
	case mark != "":
		return mark + "\n\n> ▣ *" + text + "*"
	}
	return "> ▣ *" + text + "*"
}

// minImageWidth skips icons, flags and similar decorations.
const minImageWidth = 80

// image records img (if it is a real picture) and returns its marker line.
func (c *converter) image(img *html.Node) string {
	if img == nil || c.opts.HideImages || c.inTable > 0 || c.inInfobox > 0 {
		return ""
	}
	src := attr(img, "src")
	w, _ := strconv.Atoi(attr(img, "width"))
	h, _ := strconv.Atoi(attr(img, "height"))
	if src == "" || strings.HasPrefix(src, "data:") || w < minImageWidth || h < 16 {
		return ""
	}
	p, _ := c.resolve(src)
	if p == "" {
		return ""
	}
	c.images = append(c.images, Image{Src: p, Width: w, Height: h, Alt: strings.TrimSpace(attr(img, "alt"))})
	return markOpen(ImageMark, len(c.images)-1)
}

// ---------- tables ----------

type cell struct {
	node    *html.Node
	text    string
	header  bool
	colspan int
}

// rows returns the table's cells with their text rendered.
func (c *converter) rows(table *html.Node) [][]cell {
	rows := c.rowCells(table)
	for _, r := range rows {
		for i := range r {
			r[i].text = c.cellText(r[i].node)
		}
	}
	return rows
}

// rowCells returns the table's structure (rows of cells) without rendering.
func (c *converter) rowCells(table *html.Node) [][]cell {
	var trs []*html.Node
	// collect rows not belonging to nested tables
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
			if ch.Type != html.ElementNode {
				continue
			}
			switch ch.DataAtom {
			case atom.Tr:
				if !c.skip(ch) {
					trs = append(trs, ch)
				}
			case atom.Table:
			default:
				walk(ch)
			}
		}
	}
	walk(table)
	var out [][]cell
	for _, tr := range trs {
		var row []cell
		for td := tr.FirstChild; td != nil; td = td.NextSibling {
			if td.Type != html.ElementNode || (td.DataAtom != atom.Td && td.DataAtom != atom.Th) || c.skip(td) {
				continue
			}
			cs, _ := strconv.Atoi(attr(td, "colspan"))
			if cs < 1 {
				cs = 1
			}
			if cs > 50 {
				cs = 50
			}
			row = append(row, cell{node: td, header: td.DataAtom == atom.Th, colspan: cs})
		}
		if len(row) > 0 {
			out = append(out, row)
		}
	}
	return out
}

// cellText renders a table cell as a single line of inline markdown.
func (c *converter) cellText(td *html.Node) string {
	s := c.blocks(td)
	s = strings.ReplaceAll(s, "\\\n", " · ")
	lines := strings.Split(s, "\n")
	var parts []string
	for _, l := range lines {
		l = strings.TrimSpace(l)
		l = strings.TrimPrefix(l, "> ")
		if l == "" || l == ">" || strings.HasPrefix(l, "```") {
			continue
		}
		if strings.HasPrefix(l, "|") {
			// nested table row: flatten its cells into plain inline text
			if sepRowRe.MatchString(l) {
				continue
			}
			var cells []string
			for _, c := range splitRow(l) {
				if c = strings.TrimSpace(c); c != "" {
					cells = append(cells, c)
				}
			}
			if len(cells) == 0 {
				continue
			}
			l = strings.Join(cells, " ")
		} else if l == "---" {
			continue
		}
		if strings.HasPrefix(l, "- ") {
			l = "• " + l[2:]
		}
		l = strings.TrimLeft(l, "#")
		parts = append(parts, strings.TrimSpace(l))
	}
	out := strings.Join(parts, " · ")
	out = strings.ReplaceAll(out, "|", "\\|")
	out = strings.ReplaceAll(out, "\\\\|", "\\|")
	return out
}

var sepRowRe = regexp.MustCompile(`^\|(\s*:?-{3,}:?\s*\|)+$`)

// splitRow splits a markdown table row on unescaped pipes.
func splitRow(l string) []string {
	l = strings.TrimSpace(l)
	l = strings.TrimPrefix(l, "|")
	l = strings.TrimSuffix(l, "|")
	var out []string
	var cur strings.Builder
	for i := 0; i < len(l); i++ {
		if l[i] == '\\' && i+1 < len(l) {
			cur.WriteByte(l[i])
			cur.WriteByte(l[i+1])
			i++
			continue
		}
		if l[i] == '|' {
			out = append(out, cur.String())
			cur.Reset()
			continue
		}
		cur.WriteByte(l[i])
	}
	return append(out, cur.String())
}

func (c *converter) table(n *html.Node) string {
	if hasClass(n, "infobox") || hasClass(n, "infobox_v2") || hasClass(n, "infobox_v3") {
		return c.infobox(n)
	}
	c.inTable++ // images can't be shown inside table cells
	defer func() { c.inTable-- }()
	rows := c.rowCells(n)
	if len(rows) == 0 {
		return ""
	}
	// Layout tables (single cell / single row without headers): flatten.
	maxCols := 0
	hasHeader := false
	for _, r := range rows {
		cols := 0
		for _, cl := range r {
			cols += cl.colspan
			hasHeader = hasHeader || cl.header
		}
		maxCols = max(maxCols, cols)
	}
	if maxCols <= 1 || (len(rows) == 1 && !hasHeader) {
		w := &blockWriter{}
		for _, r := range rows {
			for _, cl := range r {
				if s := c.blocks(cl.node); s != "" {
					w.block(s)
				}
			}
		}
		return w.String()
	}
	for _, r := range rows {
		for i := range r {
			r[i].text = c.cellText(r[i].node)
		}
	}
	var b strings.Builder
	if capN := find(n, func(x *html.Node) bool { return x.DataAtom == atom.Caption }); capN != nil {
		if t := strings.TrimSpace(collapseInline(c.inlineChildren(capN))); t != "" {
			b.WriteString("**" + strings.ReplaceAll(t, "**", "") + "**\n\n")
		}
	}
	if maxCols > maxTableCols {
		return strings.TrimSpace(b.String() + c.wideTable(rows))
	}
	expand := func(r []cell) []string {
		var out []string
		for _, cl := range r {
			out = append(out, cl.text)
			for i := 1; i < cl.colspan; i++ {
				out = append(out, "")
			}
		}
		for len(out) < maxCols {
			out = append(out, "")
		}
		return out[:maxCols]
	}
	writeRow := func(cols []string) {
		b.WriteString("|")
		for _, col := range cols {
			if col == "" {
				col = " "
			}
			b.WriteString(" " + col + " |")
		}
		b.WriteString("\n")
	}
	start := 0
	// Use first row as header if it's all <th>, else synthesize an empty header.
	allTh := true
	for _, cl := range rows[0] {
		allTh = allTh && cl.header
	}
	if allTh {
		writeRow(expand(rows[0]))
		start = 1
	} else {
		writeRow(make([]string, maxCols))
	}
	b.WriteString("|" + strings.Repeat(" --- |", maxCols) + "\n")
	for _, r := range rows[start:] {
		cols := expand(r)
		for i, cl := range r {
			if cl.header && i < len(cols) && cols[i] != "" {
				cols[i] = bold(cols[i])
			}
		}
		writeRow(cols)
	}
	return strings.TrimRight(b.String(), "\n")
}

// maxTableCols is the widest table rendered as a grid; wider tables become
// one line per row, which stays readable in a terminal.
const maxTableCols = 10

func (c *converter) wideTable(rows [][]cell) string {
	var header []string
	start := 0
	allTh := true
	for _, cl := range rows[0] {
		allTh = allTh && cl.header
	}
	if allTh {
		for _, cl := range rows[0] {
			header = append(header, strings.ReplaceAll(cl.text, "**", ""))
			for i := 1; i < cl.colspan; i++ {
				header = append(header, "")
			}
		}
		start = 1
	}
	var lines []string
	for _, r := range rows[start:] {
		var parts []string
		col := 0
		for _, cl := range r {
			t := strings.TrimSpace(cl.text)
			if t != "" {
				if col < len(header) && header[col] != "" && len(parts) > 0 {
					t = header[col] + ": " + t
				}
				parts = append(parts, t)
			}
			col += cl.colspan
		}
		if len(parts) == 0 {
			continue
		}
		first := bold(parts[0])
		if len(parts) == 1 {
			lines = append(lines, "- "+first)
		} else {
			lines = append(lines, "- "+first+" — "+strings.Join(parts[1:], " · "))
		}
	}
	return strings.Join(lines, "\n")
}

// infobox renders an infobox as a two-column key/value table. Rows that
// span the whole box (images, captions, mottos) go into the value column so
// the key column stays narrow.
func (c *converter) infobox(n *html.Node) string {
	// The first real picture (portrait, flag of a country, …) is shown above
	// the table, since images can't live inside table cells.
	lead := c.image(find(n, func(x *html.Node) bool {
		w, _ := strconv.Atoi(attr(x, "width"))
		return x.DataAtom == atom.Img && w >= minImageWidth
	}))
	t := c.infoboxTable(n)
	if lead != "" {
		if t == "" {
			return lead
		}
		return lead + "\n\n" + t
	}
	return t
}

func (c *converter) infoboxTable(n *html.Node) string {
	c.inInfobox++
	rows := c.rows(n)
	c.inInfobox--
	if len(rows) == 0 {
		return ""
	}
	title := ""
	var body [][2]string
	for _, r := range rows {
		if len(r) == 1 {
			t := r[0].text
			if t == "" {
				continue
			}
			if title == "" && r[0].header && len(body) == 0 {
				title = t
				continue
			}
			if r[0].header {
				body = append(body, [2]string{bold(t), ""})
			} else {
				body = append(body, [2]string{"", t})
			}
			continue
		}
		k := r[0].text
		var vs []string
		for _, cl := range r[1:] {
			if cl.text != "" {
				vs = append(vs, cl.text)
			}
		}
		v := strings.Join(vs, " · ")
		if k == "" && v == "" {
			continue
		}
		if k != "" {
			k = bold(k)
		}
		body = append(body, [2]string{k, v})
	}
	if len(body) == 0 && title == "" {
		return ""
	}
	var b strings.Builder
	if len(body) == 0 {
		return bold(title)
	}
	if title != "" && len([]rune(unescapeText(title))) <= 40 {
		b.WriteString("| " + bold(title) + " |   |\n| --- | --- |\n")
	} else {
		if title != "" {
			b.WriteString(bold(title) + "\n\n")
		}
		b.WriteString("|   |   |\n| --- | --- |\n")
	}
	for _, kv := range body {
		k, v := kv[0], kv[1]
		if k == "" {
			k = " "
		}
		if v == "" {
			v = " "
		}
		b.WriteString("| " + k + " | " + v + " |\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// ---------- inline rendering ----------

func (c *converter) inlineChildren(n *html.Node) string {
	var b strings.Builder
	for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
		if c.skip(ch) {
			continue
		}
		switch ch.Type {
		case html.TextNode:
			b.WriteString(escapeText(ch.Data))
		case html.ElementNode:
			if isBlock(ch) {
				// block inside inline context: render and join with spaces/breaks
				s := c.blocks(&html.Node{Type: html.ElementNode, FirstChild: ch, LastChild: ch})
				s = strings.TrimSpace(s)
				if s != "" {
					b.WriteString(" " + strings.ReplaceAll(s, "\n\n", "\x00") + " ")
				}
				continue
			}
			b.WriteString(c.inline(ch))
		}
	}
	return b.String()
}

// wrap surrounds trimmed inner text with markers, keeping outer whitespace.
func wrap(inner, open, close string) string {
	t := strings.TrimSpace(inner)
	if t == "" {
		return inner
	}
	lead := ""
	if len(inner) > 0 && unicode.IsSpace(rune(inner[0])) {
		lead = " "
	}
	trail := ""
	if len(inner) > 0 && unicode.IsSpace(rune(inner[len(inner)-1])) {
		trail = " "
	}
	return lead + open + t + close + trail
}

func (c *converter) inline(n *html.Node) string {
	if c.skip(n) {
		return ""
	}
	if n.Type == html.TextNode {
		return escapeText(n.Data)
	}
	if n.Type != html.ElementNode {
		return ""
	}
	// math
	if hasClass(n, "mwe-math-element") {
		return c.math(n)
	}
	switch n.DataAtom {
	case atom.Br:
		return "\x00"
	case atom.B, atom.Strong:
		if c.inLink > 0 {
			return c.inlineChildren(n)
		}
		return wrap(c.inlineChildren(n), "**", "**")
	case atom.I, atom.Em, atom.Var, atom.Dfn:
		if c.inLink > 0 {
			return c.inlineChildren(n)
		}
		return wrap(c.inlineChildren(n), "*", "*")
	case atom.S, atom.Del, atom.Strike:
		return wrap(c.inlineChildren(n), "~~", "~~")
	case atom.Code, atom.Kbd, atom.Tt, atom.Samp:
		t := collapse(textContent(n))
		if strings.TrimSpace(t) == "" {
			return t
		}
		return wrap(t, "`", "`")
	case atom.Sup:
		if hasClass(n, "reference") || hasClass(n, "mw-ref") {
			return c.refMark(n)
		}
		return toScript(collapse(textContent(n)), superscripts, "^")
	case atom.Sub:
		return toScript(collapse(textContent(n)), subscripts, "_")
	case atom.Img:
		return c.inlineImage(n)
	case atom.A:
		return c.anchor(n)
	case atom.Q:
		return "“" + c.inlineChildren(n) + "”"
	}
	return c.inlineChildren(n)
}

func (c *converter) inlineImage(n *html.Node) string {
	if c.opts.HideImages {
		return ""
	}
	if hasAnyClass(n, "mwe-math-fallback-image-inline", "mwe-math-fallback-image-display") {
		alt := attr(n, "alt")
		if alt != "" {
			return "`" + texToUnicode(alt) + "`"
		}
	}
	w, _ := strconv.Atoi(attr(n, "width"))
	if (w > 0 && w < 60) || c.inInfobox > 0 {
		return "" // icons, flags; infobox images are described by captions
	}
	alt := strings.TrimSpace(attr(n, "alt"))
	if alt == "" {
		return ""
	}
	return " ▣ " + escapeText(alt) + " "
}

func (c *converter) refMark(n *html.Node) string {
	t := strings.TrimSpace(collapse(textContent(n)))
	t = strings.TrimSuffix(strings.TrimPrefix(t, "["), "]")
	if t == "" {
		return ""
	}
	var label string
	if s := toScriptStrict(t, superscripts); s != "" {
		label = s
	} else {
		label = "⁽" + escapeText(t) + "⁾"
	}
	// Make it navigable to the footnote.
	if a := find(n, func(x *html.Node) bool { return x.DataAtom == atom.A }); a != nil {
		href := attr(a, "href")
		if strings.HasPrefix(href, "#") {
			idx := len(c.links)
			c.links = append(c.links, Link{Fragment: href[1:], Text: "[" + t + "]"})
			return "[" + markOpen(LinkStart, idx) + label + linkEndS + "](#" + strconv.Itoa(idx) + ")"
		}
	}
	return label
}

func (c *converter) anchor(n *html.Node) string {
	href := attr(n, "href")
	c.inLink++
	text := c.inlineChildren(n)
	c.inLink--
	if strings.TrimSpace(text) == "" {
		return text
	}
	if href == "" || hasClass(n, "mw-selflink") {
		return text
	}
	// Strip any markdown link syntax that could clash; keep text simple.
	plain := strings.TrimSpace(collapse(text))
	var l Link
	switch {
	case strings.HasPrefix(href, "#"):
		l = Link{Fragment: href[1:]}
	case strings.Contains(href, "://") || strings.HasPrefix(href, "//") || strings.HasPrefix(href, "mailto:"):
		l = Link{External: href}
	default:
		target, frag := c.resolve(href)
		if target == "" && frag == "" {
			return text
		}
		l = Link{Target: target, Fragment: frag}
	}
	l.Text = unescapeText(plain)
	idx := len(c.links)
	c.links = append(c.links, l)
	return wrap(text, "["+markOpen(LinkStart, idx), linkEndS+"](#"+strconv.Itoa(idx)+")")
}

// resolve turns a relative href into a ZIM content path and fragment.
func (c *converter) resolve(href string) (string, string) {
	frag := ""
	if i := strings.IndexByte(href, '#'); i >= 0 {
		frag = href[i+1:]
		href = href[:i]
	}
	if i := strings.IndexByte(href, '?'); i >= 0 {
		href = href[:i]
	}
	if href == "" {
		return "", frag
	}
	if p, err := url.PathUnescape(href); err == nil {
		href = p
	}
	var p string
	if strings.HasPrefix(href, "/") {
		p = strings.TrimPrefix(path.Clean(href), "/")
	} else {
		p = path.Join(c.base, href)
	}
	p = strings.TrimPrefix(p, "./")
	// Old-scheme archives link to ../A/Foo etc.
	for strings.HasPrefix(p, "../") {
		p = p[3:]
	}
	return p, frag
}

func (c *converter) math(n *html.Node) string {
	tex := ""
	if m := find(n, func(x *html.Node) bool { return x.DataAtom == atom.Math }); m != nil {
		tex = attr(m, "alttext")
		if tex == "" {
			if an := find(m, func(x *html.Node) bool { return x.Data == "annotation" }); an != nil {
				tex = textContent(an)
			}
		}
	}
	if tex == "" {
		if img := find(n, func(x *html.Node) bool { return x.DataAtom == atom.Img }); img != nil {
			tex = attr(img, "alt")
		}
	}
	if tex == "" {
		return ""
	}
	u := texToUnicode(tex)
	if strings.Contains(u, "`") {
		return "``" + u + "``"
	}
	return "`" + u + "`"
}

// bold wraps inline markdown in ** after removing nested bold markers.
func bold(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "**", ""))
	if s == "" {
		return s
	}
	return "**" + s + "**"
}

func (c *converter) addAnchor(a Anchor) string {
	idx := len(c.anchors)
	c.anchors = append(c.anchors, a)
	return markOpen(AnchorMark, idx)
}

// ---------- text helpers ----------

var mdEscaper = strings.NewReplacer(
	`\`, `\\`, "`", "\\`", `*`, `\*`, `_`, `\_`, `[`, `\[`, `]`, `\]`,
	`<`, `\<`, `>`, `\>`, `#`, `\#`, `|`, `\|`, `~`, `\~`,
	"\u206a", "", "\u206b", "", "\u206c", "", "\u206d", "", "\u206e", "", "\u206f", "", "\ufff9", "",
	"\ufeff", "", "\u200e", "", "\u200f", "",
)

func escapeText(s string) string { return mdEscaper.Replace(s) }

var mdUnescaper = regexp.MustCompile(`\\([\\` + "`" + `*_\[\]<>#|~])`)

func unescapeText(s string) string {
	s = stripMarkers(s)
	return mdUnescaper.ReplaceAllString(s, "$1")
}

var (
	multiBlank = regexp.MustCompile(`\n{3,}`)
	trailingWS = regexp.MustCompile(`[ \t]+\n`)
)

func tidy(s string) string {
	s = trailingWS.ReplaceAllString(s, "\n")
	s = multiBlank.ReplaceAllString(s, "\n\n")
	return strings.TrimSpace(s) + "\n"
}

var superscripts = map[rune]rune{
	'0': '⁰', '1': '¹', '2': '²', '3': '³', '4': '⁴', '5': '⁵', '6': '⁶', '7': '⁷', '8': '⁸', '9': '⁹',
	'+': '⁺', '-': '⁻', '−': '⁻', '=': '⁼', '(': '⁽', ')': '⁾', 'n': 'ⁿ', 'i': 'ⁱ',
	'a': 'ᵃ', 'b': 'ᵇ', 'c': 'ᶜ', 'd': 'ᵈ', 'e': 'ᵉ', 'f': 'ᶠ', 'g': 'ᵍ', 'h': 'ʰ', 'j': 'ʲ',
	'k': 'ᵏ', 'l': 'ˡ', 'm': 'ᵐ', 'o': 'ᵒ', 'p': 'ᵖ', 'r': 'ʳ', 's': 'ˢ', 't': 'ᵗ', 'u': 'ᵘ',
	'v': 'ᵛ', 'w': 'ʷ', 'x': 'ˣ', 'y': 'ʸ', 'z': 'ᶻ', ' ': ' ',
}

var subscripts = map[rune]rune{
	'0': '₀', '1': '₁', '2': '₂', '3': '₃', '4': '₄', '5': '₅', '6': '₆', '7': '₇', '8': '₈', '9': '₉',
	'+': '₊', '-': '₋', '−': '₋', '=': '₌', '(': '₍', ')': '₎', 'a': 'ₐ', 'e': 'ₑ', 'o': 'ₒ',
	'x': 'ₓ', 'h': 'ₕ', 'k': 'ₖ', 'l': 'ₗ', 'm': 'ₘ', 'n': 'ₙ', 'p': 'ₚ', 's': 'ₛ', 't': 'ₜ',
	'i': 'ᵢ', 'j': 'ⱼ', 'r': 'ᵣ', 'u': 'ᵤ', 'v': 'ᵥ', ' ': ' ',
}

func toScriptStrict(s string, table map[rune]rune) string {
	var b strings.Builder
	for _, r := range s {
		m, ok := table[r]
		if !ok {
			return ""
		}
		b.WriteRune(m)
	}
	return b.String()
}

func toScript(s string, table map[rune]rune, fallback string) string {
	t := strings.TrimSpace(s)
	if t == "" {
		return s
	}
	if r := toScriptStrict(t, table); r != "" {
		return r
	}
	if utf8.RuneCountInString(t) == 1 {
		return fallback + escapeText(t)
	}
	return fallback + "(" + escapeText(t) + ")"
}
