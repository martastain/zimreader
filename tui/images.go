package tui

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"math/rand/v2"
	"os"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	xansi "github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/ansi/kitty"
	"github.com/charmbracelet/x/ansi/sixel"
	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp"

	"zimreader/render"
	"zimreader/zim"
)

// Images are decoded in the background when they come near the viewport and
// drawn in one of three ways:
//
//   - blocks: each cell is two pixels, drawn with "▀" in fg/bg colours. The
//     result is plain text, so it scrolls and overlays like everything else.
//   - kitty: the picture is sent once with the kitty graphics protocol as a
//     virtual placement; the page then contains Unicode placeholder cells
//     (U+10EEEE + row/column diacritics, colour = image id). Also plain text.
//   - sixel: image rows are left blank and the visible part of each picture is
//     drawn after the frame, from the footer line, with the cursor saved and
//     restored around it so bubbletea's bookkeeping stays right.

type imgKey struct {
	src        string
	cols, rows int
}

type imgEntry struct {
	loading bool
	err     error
	blocks  []string    // blocks mode
	kittyID uint32      // kitty mode
	pix     *image.RGBA // sixel mode: scaled to cols*cellW x rows*cellH
	sixels  map[[2]int]string
	used    uint64
}

type imgLoadedMsg struct {
	key   imgKey
	entry *imgEntry
	kitty string // transmission to write
}

const maxCachedImages = 48

type imageStore struct {
	m       map[imgKey]*imgEntry
	tick    uint64
	kittyID uint32
}

func newImageStore() *imageStore {
	return &imageStore{m: map[imgKey]*imgEntry{}, kittyID: rand.Uint32N(1 << 22)}
}

func (s *imageStore) nextKittyID() uint32 {
	s.kittyID = (s.kittyID + 1) & 0xffffff
	if s.kittyID == 0 {
		s.kittyID = 1
	}
	return s.kittyID
}

// evict drops the least recently used images beyond the cache size and
// returns kitty delete commands for them.
func (s *imageStore) evict() string {
	var out strings.Builder
	for len(s.m) > maxCachedImages {
		var oldest imgKey
		var o *imgEntry
		for k, e := range s.m {
			if !e.loading && (o == nil || e.used < o.used) {
				oldest, o = k, e
			}
		}
		if o == nil {
			break
		}
		if o.kittyID != 0 {
			out.WriteString(kittyDelete(o.kittyID))
		}
		delete(s.m, oldest)
	}
	return out.String()
}

func kittyDelete(id uint32) string {
	return xansi.KittyGraphics(nil, "a=d", "d=I", fmt.Sprintf("i=%d", id), "q=2")
}

// imageLayout sizes pictures: roughly one column per 8 CSS pixels (thumbnails
// are 200–300 px wide), with the height following the aspect ratio and the
// terminal's cell shape, and at most two thirds of the screen tall.
func (m *model) imageLayout() render.ImageLayout {
	if !m.imagesOn || m.gfx.Mode == ImagesNone {
		return nil
	}
	cw, ch := m.gfx.cell()
	maxRows := max(m.bodyHeight()*2/3, 6)
	return func(img render.Image, maxCols int) (int, int) {
		if img.Width <= 0 || img.Height <= 0 || maxCols < 8 {
			return 0, 0
		}
		aspect := float64(img.Height) / float64(img.Width) * float64(cw) / float64(ch) // rows per column
		cols := min(int(math.Ceil(float64(img.Width)/8)), maxCols-2)
		rows := int(math.Round(float64(cols) * aspect))
		if rows > maxRows {
			rows = maxRows
			cols = max(int(math.Round(float64(rows)/aspect)), 1)
		}
		return cols, max(rows, 1)
	}
}

// imageCmds starts loading the images on or near the screen.
func (m *model) imageCmds() tea.Cmd {
	if m.page == nil || !m.imagesOn || m.gfx.Mode == ImagesNone || len(m.page.Images) == 0 {
		return nil
	}
	h := m.bodyHeight()
	var cmds []tea.Cmd
	for _, ip := range m.page.Images {
		if ip.Line+ip.Rows < m.offset-h || ip.Line > m.offset+2*h {
			continue
		}
		key := imgKey{m.page.Doc.Images[ip.Index].Src, ip.Cols, ip.Rows}
		if e, ok := m.imgs.m[key]; ok {
			m.imgs.tick++
			e.used = m.imgs.tick
			continue
		}
		e := &imgEntry{loading: true}
		m.imgs.m[key] = e
		var id uint32
		if m.gfx.Mode == ImagesKitty {
			id = m.imgs.nextKittyID()
		}
		a, g := m.a, m.gfx
		cmds = append(cmds, func() tea.Msg {
			ne, seq := prepareImage(a, key, g, id)
			return imgLoadedMsg{key: key, entry: ne, kitty: seq}
		})
	}
	return tea.Batch(cmds...)
}

func (m *model) imageLoaded(msg imgLoadedMsg) {
	m.imgs.tick++
	msg.entry.used = m.imgs.tick
	m.imgs.m[msg.key] = msg.entry
	var out strings.Builder
	if msg.kitty != "" {
		out.WriteString(msg.kitty)
	}
	out.WriteString(m.imgs.evict())
	if out.Len() > 0 {
		// Written straight to the terminal (bubbletea has no API for raw
		// output); os.File serialises this with the renderer's writes.
		os.Stdout.WriteString(m.wrapPassthrough(out.String()))
	}
}

func (m *model) wrapPassthrough(seq string) string {
	if !m.gfx.Tmux || seq == "" {
		return seq
	}
	// tmux needs each APC wrapped separately
	var b strings.Builder
	for _, part := range strings.SplitAfter(seq, "\x1b\\") {
		if part != "" {
			b.WriteString(xansi.TmuxPassthrough(part))
		}
	}
	return b.String()
}

// cleanupImages removes our pictures from the terminal's memory (kitty).
func (m *model) cleanupImages() {
	var out strings.Builder
	for _, e := range m.imgs.m {
		if e.kittyID != 0 {
			out.WriteString(kittyDelete(e.kittyID))
		}
	}
	if out.Len() > 0 {
		os.Stdout.WriteString(m.wrapPassthrough(out.String()))
	}
}

var errNotRaster = errors.New("not a raster image")

func decodeImage(a *zim.Archive, src string) (image.Image, error) {
	e, err := a.FindContent(src)
	if err != nil {
		return nil, err
	}
	if e, err = e.Resolve(); err != nil {
		return nil, err
	}
	if mt := e.MimeType(); strings.Contains(mt, "svg") || !strings.HasPrefix(mt, "image/") {
		return nil, errNotRaster
	}
	data, err := e.Content()
	if err != nil {
		return nil, err
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	// Composite over white like Wikipedia does: diagrams are often black
	// lines on a transparent background and vanish on a dark terminal.
	b := img.Bounds()
	flat := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(flat, flat.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	draw.Draw(flat, flat.Bounds(), img, b.Min, draw.Over)
	return flat, nil
}

func scale(img image.Image, w, h int) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, max(w, 1), max(h, 1)))
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), img, img.Bounds(), draw.Src, nil)
	return dst
}

// prepareImage runs in the background: decode, scale and encode for the mode.
func prepareImage(a *zim.Archive, k imgKey, g Graphics, kittyID uint32) (*imgEntry, string) {
	img, err := decodeImage(a, k.src)
	if err != nil {
		return &imgEntry{err: err}, ""
	}
	e := &imgEntry{}
	switch g.Mode {
	case ImagesKitty:
		// Send the original thumbnail and let the terminal scale it into
		// the cols x rows box.
		var buf bytes.Buffer
		err := kitty.EncodeGraphics(&buf, img, &kitty.Options{
			Action: kitty.TransmitAndPut, Transmission: kitty.Direct, Format: kitty.PNG,
			ID: int(kittyID), Quite: 2, Chunk: true, VirtualPlacement: true,
			Columns: k.cols, Rows: k.rows,
		})
		if err != nil {
			return &imgEntry{err: err}, ""
		}
		e.kittyID = kittyID
		return e, buf.String()
	case ImagesSixel:
		cw, ch := g.cell()
		e.pix = scale(img, k.cols*cw, k.rows*ch)
		e.sixels = map[[2]int]string{}
	default:
		e.blocks = halfBlocks(scale(img, k.cols, k.rows*2), g.TrueColor)
	}
	return e, ""
}

// halfBlocks renders two pixel rows per text row with "▀".
func halfBlocks(img *image.RGBA, trueColor bool) []string {
	b := img.Bounds()
	rows := make([]string, 0, b.Dy()/2)
	for y := 0; y+1 < b.Dy(); y += 2 {
		var sb strings.Builder
		var lastFg, lastBg string
		for x := 0; x < b.Dx(); x++ {
			fg := colorSeq(img.RGBAAt(x, y), true, trueColor)
			bg := colorSeq(img.RGBAAt(x, y+1), false, trueColor)
			if fg != lastFg {
				sb.WriteString(fg)
				lastFg = fg
			}
			if bg != lastBg {
				sb.WriteString(bg)
				lastBg = bg
			}
			sb.WriteString("▀")
		}
		sb.WriteString("\x1b[39;49m")
		rows = append(rows, sb.String())
	}
	return rows
}

func colorSeq(c color.RGBA, fg, trueColor bool) string {
	p := 38
	if !fg {
		p = 48
	}
	if trueColor {
		return fmt.Sprintf("\x1b[%d;2;%d;%d;%dm", p, c.R, c.G, c.B)
	}
	return fmt.Sprintf("\x1b[%d;5;%dm", p, ansi256(c))
}

// ansi256 maps a colour to the xterm 256-colour cube or grey ramp.
func ansi256(c color.RGBA) int {
	q := func(v uint8) int {
		if v < 48 {
			return 0
		}
		if v < 115 {
			return 1
		}
		return (int(v) - 35) / 40
	}
	r, g, b := q(c.R), q(c.G), q(c.B)
	cube := 16 + 36*r + 6*g + b
	if r == g && g == b {
		// grey ramp is finer for neutral colours
		avg := (int(c.R) + int(c.G) + int(c.B)) / 3
		if avg > 8 && avg < 238 {
			return 232 + (avg-8)/10
		}
	}
	return cube
}

// kittyRow returns placeholder cells for one row of a kitty virtual placement.
func kittyRow(id uint32, row, cols int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "\x1b[38;2;%d;%d;%dm", id>>16&255, id>>8&255, id&255)
	for c := range cols {
		b.WriteRune(kitty.Placeholder)
		b.WriteRune(kitty.Diacritic(row))
		b.WriteRune(kitty.Diacritic(c))
	}
	b.WriteString("\x1b[39m")
	return b.String()
}

// sixelCrop encodes image rows [r0,r1) (in cells) as a sixel sequence.
func (e *imgEntry) sixelCrop(r0, r1, cellH int) string {
	k := [2]int{r0, r1}
	if s, ok := e.sixels[k]; ok {
		return s
	}
	b := e.pix.Bounds()
	y0 := r0 * cellH
	// Sixels are drawn in bands of 6 pixels; never spill below the last row.
	h := ((r1 - r0) * cellH) / 6 * 6
	if h <= 0 {
		return ""
	}
	sub := e.pix.SubImage(image.Rect(0, y0, b.Dx(), min(y0+h, b.Dy()))).(*image.RGBA)
	// the encoder expects a zero-based image
	crop := image.NewRGBA(image.Rect(0, 0, sub.Bounds().Dx(), sub.Bounds().Dy()))
	draw.Draw(crop, crop.Bounds(), sub, sub.Bounds().Min, draw.Src)
	var buf bytes.Buffer
	if err := (&sixel.Encoder{}).Encode(&buf, crop); err != nil {
		return ""
	}
	s := xansi.SixelGraphics(0, 1, 0, buf.Bytes())
	if len(e.sixels) > 8 {
		clear(e.sixels)
	}
	e.sixels[k] = s
	return s
}

// imageRows overlays pictures onto the visible body lines. For sixel it
// returns the drawing sequence to emit after the frame.
func (m *model) imageRows(lines []string, pad string) string {
	if m.page == nil || len(m.page.Images) == 0 {
		return ""
	}
	h := len(lines)
	_, ch := m.gfx.cell()
	var draws strings.Builder
	for _, ip := range m.page.Images {
		r0 := max(m.offset-ip.Line, 0)
		r1 := min(ip.Rows, m.offset+h-ip.Line)
		if r0 >= r1 {
			continue
		}
		key := imgKey{m.page.Doc.Images[ip.Index].Src, ip.Cols, ip.Rows}
		e := m.imgs.m[key]
		indent := pad + strings.Repeat(" ", ip.Col)
		ready := e != nil && !e.loading && e.err == nil
		for r := r0; r < r1; r++ {
			i := ip.Line + r - m.offset
			switch {
			case !ready:
				lines[i] = ""
				if r == min(ip.Rows/2, r1-1) || r == r0 && ip.Rows/2 < r0 {
					label := "▣ loading…"
					if e != nil && e.err != nil {
						label = "▣ " + m.page.Doc.Images[ip.Index].Alt
					}
					lines[i] = indent + m.styles.dim.Render(xansi.Truncate(label, ip.Cols, "…"))
				}
			case m.gfx.Mode == ImagesKitty:
				lines[i] = indent + kittyRow(e.kittyID, r, ip.Cols)
			case m.gfx.Mode == ImagesSixel:
				lines[i] = indent + "\x1b[0m" // distinct from overlay lines, so it is repainted after them
			default:
				if r < len(e.blocks) {
					lines[i] = indent + e.blocks[r]
				}
			}
		}
		if ready && m.gfx.Mode == ImagesSixel {
			if s := e.sixelCrop(r0, r1, ch); s != "" {
				row := 1 + (ip.Line + r0 - m.offset) + 1 // header line, 1-based
				col := len(indent) + 1
				draws.WriteString("\x1b7" + xansi.CursorPosition(col, row) + s + "\x1b8")
			}
		}
	}
	return draws.String()
}
