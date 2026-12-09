package tui

import (
	"image"
	"image/color"
	"strings"
	"testing"

	xansi "github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/ansi/kitty"
	"github.com/charmbracelet/x/ansi/sixel"

	"zimreader/render"
)

func TestParseReplies(t *testing.T) {
	r, done := parseReplies("\x1b[6;20;10t\x1b[?62;4;22c")
	if !done || r.cellW != 10 || r.cellH != 20 || !r.sixel {
		t.Errorf("got %+v done=%v", r, done)
	}
	r, done = parseReplies("\x1b[?1;2c")
	if !done || r.sixel {
		t.Errorf("no-sixel terminal: %+v", r)
	}
	if _, done := parseReplies("\x1b[6;20;10t"); done {
		t.Error("done before DA1")
	}
}

func TestKittyRow(t *testing.T) {
	row := kittyRow(0x123456, 3, 7)
	if w := xansi.StringWidth(row); w != 7 {
		t.Errorf("width = %d, want 7", w)
	}
	if !strings.HasPrefix(row, "\x1b[38;2;18;52;86m") {
		t.Errorf("image id colour wrong: %q", row[:20])
	}
}

func testImage(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{uint8(x * 6), uint8(y * 4), 128, 255})
		}
	}
	return img
}

func TestSixelCrop(t *testing.T) {
	e := &imgEntry{pix: testImage(40, 60), sixels: map[[2]int]string{}}
	s := e.sixelCrop(1, 3, 20) // rows 1..2 of 20 px cells
	if !strings.HasPrefix(s, "\x1bP0;1q") || !strings.HasSuffix(s, "\x1b\\") {
		t.Fatalf("not a DCS sixel sequence: %q…", s[:min(len(s), 20)])
	}
	payload := strings.TrimSuffix(strings.TrimPrefix(s, "\x1bP0;1q"), "\x1b\\")
	img, err := (&sixel.Decoder{}).Decode(strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	// 40 px at 20 px cells is 2 rows: a whole number of 6 px bands, and
	// never taller than the rows reserved for it
	if b := img.Bounds(); b.Dx() != 40 || b.Dy() != 36 {
		t.Errorf("decoded size %v, want 40x36", b)
	}
	if xansi.StringWidth(s) != 0 {
		t.Error("sixel sequence should have zero display width")
	}
}

func TestHalfBlocks(t *testing.T) {
	rows := halfBlocks(testImage(5, 4), true)
	if len(rows) != 2 {
		t.Fatalf("rows = %d", len(rows))
	}
	for _, r := range rows {
		if xansi.StringWidth(r) != 5 || strings.Count(r, "▀") != 5 {
			t.Errorf("row %q", r)
		}
	}
	if c := ansi256(color.RGBA{255, 0, 0, 255}); c != 196 {
		t.Errorf("ansi256(red) = %d", c)
	}
}

func TestImageLayout(t *testing.T) {
	m := &model{height: 42, imagesOn: true, gfx: Graphics{Mode: ImagesBlocks, CellW: 10, CellH: 20}}
	layout := m.imageLayout()
	// 240x160 thumbnail: 30 columns, rows follow aspect and the 1:2 cell shape
	if c, r := layout(render.Image{Width: 240, Height: 160}, 98); c != 30 || r != 10 {
		t.Errorf("landscape = %dx%d", c, r)
	}
	// very tall image is capped at 2/3 of the body height
	c, r := layout(render.Image{Width: 200, Height: 2000}, 98)
	if r != 26 || c < 2 || c > 5 {
		t.Errorf("tall = %dx%d", c, r)
	}
	if c, _ := layout(render.Image{Width: 2000, Height: 100}, 50); c != 48 {
		t.Errorf("wide image not limited to the text width: %d", c)
	}
	m.imagesOn = false
	if m.imageLayout() != nil {
		t.Error("layout with images off")
	}
}

func TestKittyTransmission(t *testing.T) {
	var buf strings.Builder
	noisy := testImage(120, 120)
	for i := range noisy.Pix {
		noisy.Pix[i] ^= uint8(i * 2654435761 >> 13) // incompressible: forces several chunks
	}
	err := kitty.EncodeGraphics(&buf, noisy, &kitty.Options{
		Action: kitty.TransmitAndPut, Transmission: kitty.Direct, Format: kitty.PNG,
		ID: 5, Quite: 2, Chunk: true, VirtualPlacement: true, Columns: 30, Rows: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	s := buf.String()
	first := s[:strings.IndexByte(s, ';')]
	for _, want := range []string{"a=T", "f=100", "i=5", "q=2", "U=1", "c=30", "r=10", "m=1"} {
		if !strings.Contains(first, want) {
			t.Errorf("first chunk header %q lacks %s", first, want)
		}
	}
	if !strings.Contains(s, "m=0;") || strings.Count(s, "\x1b_G") < 2 {
		t.Error("expected several chunks ending with m=0")
	}
	m := &model{gfx: Graphics{Tmux: true}}
	if w := m.wrapPassthrough(s); strings.Count(w, "\x1bPtmux;") != strings.Count(s, "\x1b_G") {
		t.Error("each APC should get its own tmux passthrough")
	}
}
