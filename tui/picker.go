package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

type picker struct {
	files  []string
	sizes  []int64
	cursor int
	chosen string
	width  int
	height int
	st     styles
}

// PickFile shows a small chooser for multiple ZIM files. Returns "" if the
// user cancels.
func PickFile(files []string) (string, error) {
	p := &picker{files: files, st: newStyles()}
	for _, f := range files {
		var sz int64
		if st, err := os.Stat(f); err == nil {
			sz = st.Size()
		}
		p.sizes = append(p.sizes, sz)
	}
	_, err := tea.NewProgram(p, tea.WithAltScreen()).Run()
	return p.chosen, err
}

func (p *picker) Init() tea.Cmd { return nil }

func (p *picker) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		p.width, p.height = msg.Width, msg.Height
	case tea.KeyMsg:
		switch msg.String() {
		case "q", "esc", "ctrl+c":
			return p, tea.Quit
		case "up", "k":
			if p.cursor > 0 {
				p.cursor--
			}
		case "down", "j", "tab":
			if p.cursor < len(p.files)-1 {
				p.cursor++
			}
		case "enter", "l":
			p.chosen = p.files[p.cursor]
			return p, tea.Quit
		}
	}
	return p, nil
}

func humanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

func (p *picker) View() string {
	var lines []string
	lines = append(lines, p.st.key.Render("Choose a ZIM archive"), "")
	for i, f := range p.files {
		name := filepath.Base(f)
		line := fmt.Sprintf("%-50s %10s", name, humanSize(p.sizes[i]))
		if i == p.cursor {
			lines = append(lines, p.st.sel.Render(" "+line+" "))
		} else {
			lines = append(lines, " "+line)
		}
	}
	lines = append(lines, "", p.st.dim.Render("↑↓ select · enter open · q quit"))
	box := p.st.box.Render(strings.Join(lines, "\n"))
	return lipgloss.Place(p.width, p.height, lipgloss.Center, lipgloss.Center, box)
}
