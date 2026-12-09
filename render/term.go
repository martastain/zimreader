package render

import (
	"strings"
	"unicode/utf8"

	"github.com/charmbracelet/glamour"
	"github.com/charmbracelet/glamour/ansi"
	"github.com/charmbracelet/glamour/styles"
	xansi "github.com/charmbracelet/x/ansi"
)

// LinkPos is where a link appears in rendered output.
type LinkPos struct {
	Line     int
	StartCol int
	EndCol   int // on Line; if the link wraps, EndCol is the end of Line
}

// Page is a rendered document ready for display.
type Page struct {
	Doc        *Doc
	Lines      []string  // rendered lines, still containing markers
	Plain      []string  // lines with ANSI codes and markers removed (for search)
	LinkPos    []LinkPos // indexed like Doc.Links (Line = -1 when not rendered)
	Order      []int     // indexes of rendered links in reading order
	AnchorLine []int     // indexed like Doc.Anchors (-1 when not rendered)
	Images     []ImagePos
}

// ImagePos is the block of blank rows reserved for Doc.Images[Index].
type ImagePos struct {
	Index      int
	Line, Rows int // first line and number of lines
	Col, Cols  int // left column and width in cells
}

// ImageLayout decides how many cells an image occupies, given the columns
// available. Returning rows = 0 hides the image.
type ImageLayout func(img Image, maxCols int) (cols, rows int)

// StyleNames lists the built-in glamour styles.
var StyleNames = []string{"dark", "light", "dracula", "tokyo-night", "pink", "ascii", "notty"}

// StyleConfig returns a glamour style tuned for reading Wikipedia articles.
func StyleConfig(name string) ansi.StyleConfig {
	var cfg ansi.StyleConfig
	switch name {
	case "light":
		cfg = styles.LightStyleConfig
	case "dracula":
		cfg = styles.DraculaStyleConfig
	case "tokyo-night":
		cfg = styles.TokyoNightStyleConfig
	case "pink":
		cfg = styles.PinkStyleConfig
	case "ascii":
		cfg = styles.ASCIIStyleConfig
	case "notty":
		cfg = styles.NoTTYStyleConfig
	default:
		cfg = styles.DarkStyleConfig
	}
	// Article text should not be indented like a document "margin" too much.
	m := uint(1)
	cfg.Document.Margin = &m
	// Underlining links is up to Page.Display (--links), not the style.
	cfg.Link.Underline = nil
	cfg.LinkText.Underline = nil
	return cfg
}

// RenderPage renders a document at the given width. layout (may be nil)
// sizes the images; without it images take no space.
func RenderPage(doc *Doc, width int, style string, layout ImageLayout) (*Page, error) {
	r, err := glamour.NewTermRenderer(
		glamour.WithStyles(StyleConfig(style)),
		glamour.WithWordWrap(width),
		glamour.WithInlineTableLinks(true),
		glamour.WithPreservedNewLines(),
	)
	if err != nil {
		return nil, err
	}
	out, err := r.Render(doc.Markdown)
	if err != nil {
		return nil, err
	}
	out = strings.Trim(out, "\n")
	p := &Page{Doc: doc}
	p.layoutImages(strings.Split(out, "\n"), width, layout)
	p.index()
	return p, nil
}

// layoutImages replaces image marker lines by blank rows sized by layout.
func (p *Page) layoutImages(lines []string, width int, layout ImageLayout) {
	p.Lines = make([]string, 0, len(lines))
	skipBlank := false
	for _, line := range lines {
		plain := xansi.Strip(line)
		i := strings.IndexRune(plain, ImageMark)
		if i < 0 {
			if skipBlank && strings.TrimSpace(plain) == "" {
				skipBlank = false
				continue
			}
			skipBlank = false
			p.Lines = append(p.Lines, line)
			continue
		}
		n, _, ok := decodeMark(plain, i+len(string(ImageMark)), ImageMark)
		cols, rows := 0, 0
		col := xansi.StringWidth(stripMarkers(plain[:i]))
		if ok && n < len(p.Doc.Images) && layout != nil {
			cols, rows = layout(p.Doc.Images[n], width-col)
		}
		if rows <= 0 || cols <= 0 {
			// no image: drop the line and the paragraph gap after it
			skipBlank = true
			continue
		}
		p.Images = append(p.Images, ImagePos{Index: n, Line: len(p.Lines), Rows: rows, Col: col, Cols: cols})
		for range rows {
			p.Lines = append(p.Lines, "")
		}
	}
}

// ImageAt returns the index into Images of the image covering line, or -1.
func (p *Page) ImageAt(line int) int {
	for i, im := range p.Images {
		if line >= im.Line && line < im.Line+im.Rows {
			return i
		}
	}
	return -1
}

// index records the line/column of every link and anchor marker.
func (p *Page) index() {
	p.LinkPos = make([]LinkPos, len(p.Doc.Links))
	for i := range p.LinkPos {
		p.LinkPos[i].Line = -1
	}
	p.AnchorLine = make([]int, len(p.Doc.Anchors))
	for i := range p.AnchorLine {
		p.AnchorLine[i] = -1
	}
	p.Plain = make([]string, len(p.Lines))
	p.Order = p.Order[:0]
	cur := -1 // currently open link
	for ln, line := range p.Lines {
		plain := xansi.Strip(line)
		var b strings.Builder
		col := 0
		for i := 0; i < len(plain); {
			r, size := utf8.DecodeRuneInString(plain[i:])
			switch {
			case r == LinkStart:
				n, next, ok := decodeMark(plain, i+size, LinkStart)
				i = next
				if ok && n < len(p.LinkPos) {
					cur = n
					if p.LinkPos[n].Line < 0 {
						p.LinkPos[n] = LinkPos{Line: ln, StartCol: col, EndCol: col}
						p.Order = append(p.Order, n)
					}
				}
				continue
			case r == LinkEnd:
				if cur >= 0 && p.LinkPos[cur].Line == ln {
					p.LinkPos[cur].EndCol = col
				}
				cur = -1
			case r == AnchorMark:
				n, next, ok := decodeMark(plain, i+size, AnchorMark)
				i = next
				if ok && n < len(p.AnchorLine) && p.AnchorLine[n] < 0 {
					p.AnchorLine[n] = ln
				}
				continue
			case digitValue(r) >= 0:
				// stray digit (truncated marker): drop
			default:
				b.WriteRune(r)
				col += xansi.StringWidth(string(r))
			}
			i += size
		}
		if cur >= 0 && p.LinkPos[cur].Line == ln && p.LinkPos[cur].EndCol == p.LinkPos[cur].StartCol {
			p.LinkPos[cur].EndCol = col // wrapped link: clickable to end of line
		}
		p.Plain[ln] = b.String()
	}
}

// LinkStyles lists how links can be marked in the text: "color" leaves
// only the color style's own link color, "underline" also underlines them.
var LinkStyles = []string{"color", "underline"}

// linkSGR returns the escape sequences that start and end a link.
func linkSGR(links, style string) (on, off string) {
	if links == "underline" && style != "notty" {
		return "\x1b[4m", "\x1b[24m"
	}
	return "", ""
}

const (
	sgrSel      = "\x1b[7m"
	sgrSelOff   = "\x1b[27m"
	sgrMatch    = "\x1b[30;43m"
	sgrMatchOff = "\x1b[39;49m"
)

// Display returns lines [from,to) ready for the terminal, with markers
// replaced by link styling and the selected link highlighted. links is one
// of LinkStyles; style is the color style the page was rendered with.
func (p *Page) Display(from, to, selected int, links, style string) []string {
	if from < 0 {
		from = 0
	}
	if to > len(p.Lines) {
		to = len(p.Lines)
	}
	linkOn, linkOff := linkSGR(links, style)
	cur := -1
	on := func() string {
		if cur == selected && cur >= 0 {
			return sgrSel
		}
		return linkOn
	}
	off := func() string {
		if cur == selected && cur >= 0 {
			return sgrSelOff
		}
		return linkOff
	}
	out := make([]string, 0, max(to-from, 0))
	for ln := from; ln < to; ln++ {
		line := p.Lines[ln]
		var b strings.Builder
		b.Grow(len(line) + 16)
		if cur >= 0 {
			b.WriteString(on())
		}
		for i := 0; i < len(line); {
			c := line[i]
			if c == 0x1b {
				j := escEnd(line, i)
				seq := line[i:j]
				b.WriteString(seq)
				if cur >= 0 && (seq == "\x1b[0m" || seq == "\x1b[m") {
					b.WriteString(on())
				}
				i = j
				continue
			}
			if c >= 0x80 {
				r, size := utf8.DecodeRuneInString(line[i:])
				switch {
				case r == LinkStart:
					n, next, ok := decodeMark(line, i+size, LinkStart)
					i = next
					if ok {
						cur = n
						b.WriteString(on())
					}
					continue
				case r == LinkEnd:
					if cur >= 0 {
						b.WriteString(off())
					}
					cur = -1
					i += size
					continue
				case r == AnchorMark:
					_, next, _ := decodeMark(line, i+size, AnchorMark)
					i = next
					continue
				case digitValue(r) >= 0:
					i += size
					continue
				}
				b.WriteString(line[i : i+size])
				i += size
				continue
			}
			b.WriteByte(c)
			i++
		}
		if cur >= 0 {
			b.WriteString(off())
		}
		out = append(out, b.String())
	}
	return out
}

// escEnd returns the index after the escape sequence starting at s[i].
func escEnd(s string, i int) int {
	j := i + 1
	if j < len(s) && s[j] == '[' {
		j++
		for j < len(s) && (s[j] < 0x40 || s[j] > 0x7e) {
			j++
		}
		if j < len(s) {
			j++
		}
	}
	return j
}

// LinkAt returns the link index at a screen position, or -1.
func (p *Page) LinkAt(line, col int) int {
	for i, lp := range p.LinkPos {
		if lp.Line == line && col >= lp.StartCol && col < lp.EndCol {
			return i
		}
	}
	return -1
}

// AnchorByID finds an anchor's line by its id.
func (p *Page) AnchorByID(id string) int {
	for i, a := range p.Doc.Anchors {
		if a.ID == id && i < len(p.AnchorLine) {
			return p.AnchorLine[i]
		}
	}
	return -1
}

// Find returns line numbers whose plain text contains q (case-insensitive).
func (p *Page) Find(q string) []int {
	q = strings.ToLower(q)
	if q == "" {
		return nil
	}
	var res []int
	for i, l := range p.Plain {
		if strings.Contains(strings.ToLower(l), q) {
			res = append(res, i)
		}
	}
	return res
}

// Highlight wraps case-insensitive occurrences of q in an already displayed
// line. It operates on visible text only, leaving escape sequences intact.
func Highlight(line, q string) string {
	if q == "" {
		return line
	}
	plain := xansi.Strip(line)
	lp := strings.ToLower(plain)
	lq := strings.ToLower(q)
	if !strings.Contains(lp, lq) || len(lp) != len(plain) {
		return line
	}
	// mark byte ranges in plain text
	marks := make([]bool, len(plain))
	for off := 0; ; {
		i := strings.Index(lp[off:], lq)
		if i < 0 {
			break
		}
		for k := off + i; k < off+i+len(lq); k++ {
			marks[k] = true
		}
		off += i + len(lq)
	}
	var b strings.Builder
	pi := 0
	in := false
	for i := 0; i < len(line); {
		if line[i] == 0x1b {
			j := i + 1
			if j < len(line) && line[j] == '[' {
				j++
				for j < len(line) && (line[j] < 0x40 || line[j] > 0x7e) {
					j++
				}
				if j < len(line) {
					j++
				}
			}
			b.WriteString(line[i:j])
			if in {
				b.WriteString(sgrMatch)
			}
			i = j
			continue
		}
		if pi < len(marks) && marks[pi] != in {
			in = marks[pi]
			if in {
				b.WriteString(sgrMatch)
			} else {
				b.WriteString(sgrMatchOff)
			}
		}
		b.WriteByte(line[i])
		i++
		pi++
	}
	if in {
		b.WriteString("\x1b[0m")
	}
	return b.String()
}

// Prepare converts an article to a Doc.
func Prepare(src []byte, articlePath string, opts Options) (*Doc, error) {
	return Convert(src, articlePath, opts)
}
