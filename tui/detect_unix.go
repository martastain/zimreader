//go:build unix

package tui

import (
	"errors"
	"os"
	"time"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

// queryTerminal asks the terminal for its cell size and device attributes.
// The DA1 reply always comes last, so reading stops there; terminals that
// don't answer at all cost a short timeout.
func queryTerminal() termReply {
	var r termReply
	in, out := int(os.Stdin.Fd()), int(os.Stdout.Fd())
	if !term.IsTerminal(in) || !term.IsTerminal(out) {
		return r
	}
	if ws, err := unix.IoctlGetWinsize(out, unix.TIOCGWINSZ); err == nil && ws.Xpixel > 0 && ws.Col > 0 && ws.Row > 0 {
		r.cellW, r.cellH = int(ws.Xpixel)/int(ws.Col), int(ws.Ypixel)/int(ws.Row)
	}
	old, err := term.MakeRaw(in)
	if err != nil {
		return r
	}
	defer term.Restore(in, old)
	if _, err := os.Stdout.WriteString("\x1b[16t\x1b[c"); err != nil {
		return r
	}
	var buf []byte
	tmp := make([]byte, 256)
	deadline := time.Now().Add(400 * time.Millisecond)
	for {
		left := time.Until(deadline)
		if left <= 0 {
			break
		}
		fds := []unix.PollFd{{Fd: int32(in), Events: unix.POLLIN}}
		n, err := unix.Poll(fds, int(left/time.Millisecond)+1)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil || n <= 0 {
			break
		}
		k, err := unix.Read(in, tmp)
		if err != nil || k <= 0 {
			break
		}
		buf = append(buf, tmp[:k]...)
		if q, done := parseReplies(string(buf)); done {
			if r.cellW == 0 {
				r.cellW, r.cellH = q.cellW, q.cellH
			}
			r.sixel, r.answered = q.sixel, true
			break
		}
	}
	return r
}
