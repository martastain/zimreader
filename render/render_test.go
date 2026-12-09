package render

import (
	"strings"
	"testing"

	xansi "github.com/charmbracelet/x/ansi"
)

func wrapHTML(body string) []byte {
	return []byte(`<html><head><title>T</title></head><body><h1>Test Page</h1>
<div class="mw-parser-output">` + body + `</div></body></html>`)
}

func TestMarkRoundTrip(t *testing.T) {
	for _, n := range []int{0, 1, 3, 4, 15, 16, 255, 1000, 123456} {
		s := markOpen(LinkStart, n)
		got, next, ok := decodeMark(s, len(string(LinkStart)), LinkStart)
		if !ok || got != n || next != len(s) {
			t.Fatalf("n=%d: got %d next=%d ok=%v", n, got, next, ok)
		}
	}
	// truncated marker must be rejected
	s := markOpen(LinkStart, 77)
	if _, _, ok := decodeMark(s[:len(s)-3], 3, LinkStart); ok {
		t.Fatal("truncated marker accepted")
	}
}

func TestConvertLinksAndRefs(t *testing.T) {
	doc, err := Convert(wrapHTML(`<p>The <a rel="mw:WikiLink" href="Linux_kernel">Linux kernel</a> by
<a href="Linus_Torvalds">Linus</a><sup class="mw-ref reference"><a href="#cite_note-1">[1]</a></sup>
and <a href="https://example.com" class="external">ext</a>.</p>
<ol class="mw-references references"><li id="cite_note-1">A source.</li></ol>`), "Linux", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if doc.Title != "Test Page" {
		t.Errorf("title = %q", doc.Title)
	}
	want := []Link{
		{Target: "Linux_kernel", Text: "Linux kernel"},
		{Target: "Linus_Torvalds", Text: "Linus"},
		{Fragment: "cite_note-1", Text: "[1]"},
		{External: "https://example.com", Text: "ext"},
	}
	if len(doc.Links) != len(want) {
		t.Fatalf("links = %+v", doc.Links)
	}
	for i, w := range want {
		if doc.Links[i] != w {
			t.Errorf("link %d = %+v, want %+v", i, doc.Links[i], w)
		}
	}
	plain := stripMarkers(doc.Markdown)
	if !strings.Contains(plain, "[Linus](#1)[¹](#2)") {
		t.Errorf("superscript ref missing: %q", plain)
	}
	if len(doc.Anchors) != 1 || doc.Anchors[0].ID != "cite_note-1" {
		t.Errorf("anchors = %+v", doc.Anchors)
	}
}

func TestRelativeLinkResolution(t *testing.T) {
	c := &converter{base: "Foo"}
	for href, want := range map[string]string{
		"Bar":           "Foo/Bar",
		"../Baz":        "Baz",
		"./Qux#frag":    "Foo/Qux",
		"AT%26T_Corp":   "Foo/AT&T_Corp",
		"../../A/Thing": "A/Thing",
	} {
		if got, _ := c.resolve(href); got != want {
			t.Errorf("resolve(%q) = %q, want %q", href, got, want)
		}
	}
}

func TestSkipsNoise(t *testing.T) {
	doc, _ := Convert(wrapHTML(`<style>.x{}</style><div class="navbox">NAV</div>
<p>Body<span style="display:none">HIDDEN</span></p><div class="catlinks">CATS</div>`), "X", Options{})
	for _, bad := range []string{"NAV", "HIDDEN", "CATS", ".x{}"} {
		if strings.Contains(doc.Markdown, bad) {
			t.Errorf("markdown contains %q:\n%s", bad, doc.Markdown)
		}
	}
	if !strings.Contains(doc.Markdown, "Body") {
		t.Error("body text lost")
	}
}

func TestInfobox(t *testing.T) {
	doc, _ := Convert(wrapHTML(`<table class="infobox"><tbody>
<tr><th colspan="2">Prague</th></tr>
<tr><td colspan="2"><img src="x.png" alt="flag" width="200"><div>Caption</div></td></tr>
<tr><th>Country</th><td><a href="Czechia">Czechia</a></td></tr>
</tbody></table>`), "Prague", Options{})
	md := stripMarkers(doc.Markdown)
	for _, want := range []string{"| **Prague** |", "|   | Caption |", "| **Country** | [Czechia](#0) |"} {
		if !strings.Contains(md, want) {
			t.Errorf("missing %q in:\n%s", want, md)
		}
	}
	if strings.Contains(md, "flag") {
		t.Error("infobox image alt should be dropped")
	}
}

func TestTex(t *testing.T) {
	for in, want := range map[string]string{
		`{\displaystyle e^{i\pi }+1=0}`:             "e^(iπ)+1 = 0",
		`x={\frac {-b\pm {\sqrt {b^{2}-4ac}}}{2a}}`: "x = (-b±√(b²-4ac))/2a",
		`\alpha \leq \beta`:                         "α ≤ β",
		`e^{ix}=\cos x+i\sin x`:                     "eⁱˣ = cos x+i sin x",
		`\mathbb{R}^2`:                              "ℝ²",
		`\sqrt[3]{8}`:                               "∛8",
		`\begin{aligned}a&=b\\c&=d\end{aligned}`:    "a = b; c = d",
	} {
		if got := texToUnicode(in); got != want {
			t.Errorf("tex(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRenderPageIndexesLinks(t *testing.T) {
	doc, _ := Convert(wrapHTML(`<h2 id="A">Alpha</h2><p>See <a href="One">one</a> and <a href="Two">two</a>.</p>
<h2 id="B">Beta</h2><p>Text</p>`), "X", Options{})
	p, err := RenderPage(doc, 60, "dark", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Order) != 2 || p.Order[0] != 0 || p.Order[1] != 1 {
		t.Fatalf("order = %v", p.Order)
	}
	for i, lp := range p.LinkPos {
		if lp.Line < 0 || lp.EndCol <= lp.StartCol {
			t.Errorf("link %d pos = %+v", i, lp)
		}
		// clicking inside the link resolves to it
		if got := p.LinkAt(lp.Line, lp.StartCol); got != i {
			t.Errorf("LinkAt link %d = %d", i, got)
		}
		text := []rune(p.Plain[lp.Line])
		if got := string(text[lp.StartCol:lp.EndCol]); got != doc.Links[i].Text {
			t.Errorf("link %d text at position = %q, want %q", i, got, doc.Links[i].Text)
		}
	}
	if p.AnchorByID("B") <= p.AnchorByID("A") {
		t.Errorf("anchor lines A=%d B=%d", p.AnchorByID("A"), p.AnchorByID("B"))
	}
	// display output must not leak marker characters
	for _, l := range p.Display(0, len(p.Lines), 1, "underline", "dark") {
		if strings.ContainsFunc(xansi.Strip(l), isMarker) {
			t.Fatalf("marker leaked: %q", l)
		}
	}
}

func TestHighlight(t *testing.T) {
	got := Highlight("\x1b[1mHello World\x1b[0m", "world")
	if xansi.Strip(got) != "Hello World" || !strings.Contains(got, sgrMatch+"W") {
		t.Errorf("highlight = %q", got)
	}
}

func TestImages(t *testing.T) {
	doc, _ := Convert(wrapHTML(`<table class="infobox"><tr><td><img src="./_assets_/a/Lead.jpg" width="250" height="150"></td></tr>
<tr><th>Key</th><td>Value</td></tr></table>
<p>Text</p>
<figure><img src="./_assets_/a/Fig.jpg" width="200" height="100"><figcaption>A caption</figcaption></figure>
<figure><img src="Icon.png" width="20" height="20"><figcaption>Tiny</figcaption></figure>
<table><tr><td><figure><img src="InTable.jpg" width="200" height="100"></figure></td><td>x</td></tr><tr><td>a</td><td>b</td></tr></table>`), "Some_Article", Options{})
	if len(doc.Images) != 2 || doc.Images[0].Src != "_assets_/a/Lead.jpg" || doc.Images[1].Src != "_assets_/a/Fig.jpg" {
		t.Fatalf("images = %+v", doc.Images)
	}
	layout := func(img Image, maxCols int) (int, int) { return img.Width / 10, img.Height / 20 }
	p, err := RenderPage(doc, 60, "dark", layout)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Images) != 2 || p.Images[0].Rows != 7 || p.Images[1].Cols != 20 || p.Images[1].Rows != 5 {
		t.Fatalf("positions = %+v", p.Images)
	}
	fig := p.Images[1]
	if !strings.Contains(p.Plain[fig.Line+fig.Rows+1], "A caption") {
		t.Errorf("caption should follow the image:\n%s", strings.Join(p.Plain, "\n"))
	}
	if p.ImageAt(fig.Line+2) != 1 || p.ImageAt(fig.Line+fig.Rows) == 1 {
		t.Error("ImageAt")
	}
	// without a layout, images take no space and leave no marker behind
	q, _ := RenderPage(doc, 60, "dark", nil)
	if len(q.Images) != 0 || len(q.Lines) >= len(p.Lines) {
		t.Errorf("nil layout: %d images, %d vs %d lines", len(q.Images), len(q.Lines), len(p.Lines))
	}
	for _, l := range q.Display(0, len(q.Lines), -1, "color", "dark") {
		if strings.ContainsFunc(xansi.Strip(l), isMarker) {
			t.Fatalf("marker leaked: %q", l)
		}
	}
}
