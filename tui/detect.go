package tui

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
)

// ImageMode is how pictures are drawn in the terminal.
type ImageMode int

const (
	ImagesNone   ImageMode = iota
	ImagesBlocks           // Unicode half blocks with 24-bit colour; works almost everywhere
	ImagesKitty            // kitty graphics protocol with Unicode placeholders (kitty, Ghostty)
	ImagesSixel            // DEC sixel (WezTerm, foot, Konsole, xterm -ti vt340, Windows Terminal, iTerm2…)
)

var imageModeNames = []string{"none", "blocks", "kitty", "sixel"}

func (m ImageMode) String() string { return imageModeNames[m] }

// Graphics describes the terminal's picture capabilities.
type Graphics struct {
	Mode         ImageMode
	CellW, CellH int  // cell size in pixels (0 = unknown)
	TrueColor    bool // 24-bit colour, for block images
	Tmux         bool // running inside tmux: wrap kitty sequences in passthrough
}

func (g Graphics) cell() (int, int) {
	if g.CellW > 0 && g.CellH > 0 {
		return g.CellW, g.CellH
	}
	return 10, 20
}

// DetectGraphics works out how to draw images. want is "auto" or one of
// none, blocks, kitty, sixel. It may query the terminal, so call it before
// the TUI starts reading input.
func DetectGraphics(want string) (Graphics, error) {
	g := Graphics{
		TrueColor: os.Getenv("COLORTERM") == "truecolor" || os.Getenv("COLORTERM") == "24bit",
		Tmux:      os.Getenv("TMUX") != "",
	}
	want = strings.ToLower(want)
	mode := -1
	for i, n := range imageModeNames {
		if n == want {
			mode = i
		}
	}
	if mode < 0 && want != "auto" && want != "" {
		return g, fmt.Errorf("unknown image mode %q (use auto, %s)", want, strings.Join(imageModeNames, ", "))
	}
	if mode == int(ImagesNone) {
		return g, nil
	}
	q := queryTerminal()
	g.CellW, g.CellH = q.cellW, q.cellH
	if mode >= 0 {
		g.Mode = ImageMode(mode)
		return g, nil
	}

	term, prog := os.Getenv("TERM"), os.Getenv("TERM_PROGRAM")
	switch {
	case term == "xterm-kitty" || os.Getenv("KITTY_WINDOW_ID") != "",
		term == "xterm-ghostty" || prog == "ghostty" || os.Getenv("GHOSTTY_RESOURCES_DIR") != "":
		// Both support Unicode placeholders, which scroll like text.
		g.Mode = ImagesKitty
	case q.sixel:
		g.Mode = ImagesSixel
	case q.answered:
		// The terminal (or tmux in front of it) says it has no sixel; trust
		// that over its name, or pictures would be left as blank gaps.
		g.Mode = ImagesBlocks
	case prog == "WezTerm", os.Getenv("WT_SESSION") != "", strings.HasPrefix(term, "foot"),
		term == "mlterm", prog == "iTerm.app":
		g.Mode = ImagesSixel
	default:
		g.Mode = ImagesBlocks
	}
	if g.Mode == ImagesSixel && g.Tmux && !tmuxClientHas("sixel") {
		// tmux answers the query itself and claims sixel, then shows a
		// "SIXEL IMAGE" box of + signs when the outer terminal has none.
		g.Mode = ImagesBlocks
	}
	if g.Mode == ImagesBlocks && (prog == "iTerm.app" || prog == "WezTerm" || prog == "vscode") {
		g.TrueColor = true
	}
	return g, nil
}

// tmuxClientHas reports whether tmux lists feature among the attached
// terminal's features (client_termfeatures).
func tmuxClientHas(feature string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "tmux", "display-message", "-p", "#{client_termfeatures}").Output()
	if err != nil {
		return false
	}
	return slices.Contains(strings.Split(strings.TrimSpace(string(out)), ","), feature)
}

type termReply struct {
	cellW, cellH int
	sixel        bool
	answered     bool // the device attributes reply arrived
}

// parseReplies extracts the cell size (CSI 6;h;w t) and the sixel flag
// (parameter 4 in the primary device attributes, CSI ? … c).
func parseReplies(b string) (r termReply, done bool) {
	if i := strings.Index(b, "\x1b[6;"); i >= 0 {
		var h, w int
		if _, err := fmt.Sscanf(b[i:], "\x1b[6;%d;%dt", &h, &w); err == nil && w > 0 && h > 0 {
			r.cellW, r.cellH = w, h
		}
	}
	if i := strings.Index(b, "\x1b[?"); i >= 0 {
		rest := b[i+3:]
		if j := strings.IndexByte(rest, 'c'); j >= 0 {
			done = true
			for _, p := range strings.Split(rest[:j], ";") {
				if p == "4" {
					r.sixel = true
				}
			}
		}
	}
	return r, done
}
