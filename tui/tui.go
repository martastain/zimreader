// Package tui implements the interactive terminal reader.
package tui

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	xansi "github.com/charmbracelet/x/ansi"

	"zimreader/render"
	"zimreader/zim"
)

// Config configures the reader.
type Config struct {
	Archive  *zim.Archive
	File     string
	Start    *zim.Entry // nil = main page
	Style    string
	Links    string // one of render.LinkStyles
	MaxWidth int
	Options  render.Options
	Mouse    bool
	Graphics Graphics
}

type mode int

const (
	modeRead mode = iota
	modeSearch
	modeTOC
	modeFind
	modeHelp
)

type histItem struct {
	entry    *zim.Entry
	offset   int
	selected int
}

type model struct {
	cfg      Config
	a        *zim.Archive
	zimTitle string
	width    int
	height   int

	entry    *zim.Entry
	doc      *render.Doc
	page     *render.Page
	offset   int
	selected int
	loading  bool
	loadSeq  int
	err      error

	back []histItem
	fwd  []histItem

	mode        mode
	status      string
	statusUntil time.Time

	// pictures
	gfx      Graphics
	imagesOn bool
	imgs     *imageStore
	sixel    string // sixel drawing for the current frame

	// article search
	input     textinput.Model
	results   []*zim.Entry
	resCursor int
	searchSeq int
	searchErr error
	// word index build (started on first search if missing)
	indexing bool
	indexPct int
	indexCh  chan tea.Msg

	// toc
	toc       []int // indexes into doc.Anchors
	tocCursor int

	// find in page
	findInput textinput.Model
	findQuery string
	matches   []int
	matchIdx  int

	styles styles
}

type styles struct {
	header, headerTitle, badge, footer, key, dim, sel, item, redirect, err, box lipgloss.Style
}

func newStyles() styles {
	accent := lipgloss.AdaptiveColor{Light: "#5A56E0", Dark: "#7D79F6"}
	subtle := lipgloss.AdaptiveColor{Light: "#888888", Dark: "#777777"}
	barBg := lipgloss.AdaptiveColor{Light: "#E8E8F0", Dark: "#262636"}
	barFg := lipgloss.AdaptiveColor{Light: "#333344", Dark: "#C8C8D8"}
	return styles{
		header:      lipgloss.NewStyle().Background(barBg).Foreground(barFg),
		headerTitle: lipgloss.NewStyle().Background(barBg).Foreground(barFg).Bold(true).Padding(0, 1),
		badge:       lipgloss.NewStyle().Background(accent).Foreground(lipgloss.Color("#FFFFFF")).Bold(true).Padding(0, 1),
		footer:      lipgloss.NewStyle().Foreground(subtle),
		key:         lipgloss.NewStyle().Foreground(accent).Bold(true),
		dim:         lipgloss.NewStyle().Foreground(subtle),
		sel:         lipgloss.NewStyle().Foreground(lipgloss.Color("#FFFFFF")).Background(accent).Bold(true),
		item:        lipgloss.NewStyle(),
		redirect:    lipgloss.NewStyle().Foreground(subtle).Italic(true),
		err:         lipgloss.NewStyle().Foreground(lipgloss.Color("#FF5F5F")).Bold(true),
		box:         lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(accent).Padding(0, 1),
	}
}

// Run starts the interactive reader.
func Run(cfg Config) error {
	m := newModel(cfg)
	opts := []tea.ProgramOption{tea.WithAltScreen()}
	if cfg.Mouse {
		opts = append(opts, tea.WithMouseCellMotion())
	}
	_, err := tea.NewProgram(m, opts...).Run()
	m.cleanupImages()
	return err
}

func newModel(cfg Config) *model {
	ti := textinput.New()
	ti.Prompt = "  "
	ti.Placeholder = "Search articles…"
	ti.CharLimit = 200
	fi := textinput.New()
	fi.Prompt = "find: "
	fi.CharLimit = 200
	title := cfg.Archive.Metadata("Title")
	if title == "" {
		title = strings.TrimSuffix(filepath.Base(cfg.File), ".zim")
	}
	if lang := cfg.Archive.Metadata("Language"); lang != "" {
		title += " · " + lang
	}
	return &model{
		cfg: cfg, a: cfg.Archive, zimTitle: title,
		input: ti, findInput: fi, selected: -1, styles: newStyles(),
		gfx: cfg.Graphics, imagesOn: cfg.Graphics.Mode != ImagesNone, imgs: newImageStore(),
	}
}

// ---------- messages & commands ----------

type loadedMsg struct {
	seq      int
	entry    *zim.Entry
	doc      *render.Doc
	page     *render.Page
	err      error
	fragment string
	restore  *histItem
}

type searchMsg struct {
	seq     int
	results []*zim.Entry
	err     error
}

type indexProgressMsg int

type indexDoneMsg struct{ err error }

// startIndex builds the title word index in the background so search can
// match any word of a title, not just its beginning.
func (m *model) startIndex() tea.Cmd {
	if m.indexing || m.a.HasWordIndex() {
		return nil
	}
	m.indexing, m.indexPct = true, 0
	ch := make(chan tea.Msg, 1)
	m.indexCh = ch
	a := m.a
	go func() {
		last := -1
		err := a.BuildWordIndex(func(done, total int) {
			if pct := done * 100 / max(total, 1); pct != last {
				last = pct
				select {
				case ch <- indexProgressMsg(pct):
				default:
				}
			}
		})
		if err == nil {
			_, err = a.LoadWordIndex()
		}
		ch <- indexDoneMsg{err}
	}()
	return waitIndex(ch)
}

func waitIndex(ch chan tea.Msg) tea.Cmd {
	return func() tea.Msg { return <-ch }
}

type rerenderMsg struct {
	seq          int
	page         *render.Page
	err          error
	keepFraction float64
}

func (m *model) textWidth() int {
	w := m.width
	if m.cfg.MaxWidth > 0 && w > m.cfg.MaxWidth {
		w = m.cfg.MaxWidth
	}
	if w < 20 {
		w = 20
	}
	return w
}

func (m *model) leftPad() int {
	p := (m.width - m.textWidth()) / 2
	if p < 0 {
		return 0
	}
	return p
}

func (m *model) bodyHeight() int {
	h := m.height - 2
	if h < 1 {
		h = 1
	}
	return h
}

func (m *model) load(e *zim.Entry, fragment string, restore *histItem) tea.Cmd {
	m.loadSeq++
	m.loading = true
	seq := m.loadSeq
	width := m.textWidth() - 2
	style := m.cfg.Style
	opts := m.cfg.Options
	layout := m.imageLayout()
	a := m.a
	return func() tea.Msg {
		r, err := e.Resolve()
		if err != nil {
			return loadedMsg{seq: seq, err: err}
		}
		src, err := r.Content()
		if err != nil {
			return loadedMsg{seq: seq, err: err}
		}
		if !strings.HasPrefix(r.MimeType(), "text/html") {
			return loadedMsg{seq: seq, err: fmt.Errorf("%s is %s, not an article", r.Path, r.MimeType())}
		}
		if a.IsMainPage(r) {
			opts.Title = a.Metadata("Title")
		}
		doc, err := render.Prepare(src, r.Path, opts)
		if err != nil {
			return loadedMsg{seq: seq, err: err}
		}
		page, err := render.RenderPage(doc, width, style, layout)
		return loadedMsg{seq: seq, entry: r, doc: doc, page: page, err: err, fragment: fragment, restore: restore}
	}
}

func (m *model) rerender() tea.Cmd {
	if m.doc == nil {
		return nil
	}
	m.loadSeq++
	seq := m.loadSeq
	doc, width, style, layout := m.doc, m.textWidth()-2, m.cfg.Style, m.imageLayout()
	frac := 0.0
	if m.page != nil && len(m.page.Lines) > 0 {
		frac = float64(m.offset) / float64(len(m.page.Lines))
	}
	return func() tea.Msg {
		p, err := render.RenderPage(doc, width, style, layout)
		return rerenderMsg{seq: seq, page: p, err: err, keepFraction: frac}
	}
}

func (m *model) reconvert() tea.Cmd {
	if m.entry == nil {
		return nil
	}
	h := &histItem{entry: m.entry, offset: m.offset, selected: -1}
	return m.load(m.entry, "", h)
}

func (m *model) search(q string) tea.Cmd {
	m.searchSeq++
	seq := m.searchSeq
	a := m.a
	limit := max(m.bodyHeight()-3, 10)
	return func() tea.Msg {
		time.Sleep(60 * time.Millisecond) // light debounce
		res, err := a.Search(q, limit)
		return searchMsg{seq: seq, results: res, err: err}
	}
}

func (m *model) setStatus(s string) {
	m.status = s
	m.statusUntil = time.Now().Add(4 * time.Second)
}

// ---------- tea.Model ----------

func (m *model) Init() tea.Cmd {
	start := m.cfg.Start
	if start == nil {
		var err error
		start, err = m.a.MainPage()
		if err != nil {
			start, err = m.a.RandomArticle()
		}
		if err != nil {
			m.err = err
			return nil
		}
	}
	m.entry = start
	return nil // wait for WindowSizeMsg to know the width
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	mm, cmd := m.update(msg)
	if ic := m.imageCmds(); ic != nil {
		cmd = tea.Batch(cmd, ic)
	}
	return mm, cmd
}

func (m *model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case imgLoadedMsg:
		m.imageLoaded(msg)
		return m, nil
	case tea.WindowSizeMsg:
		first := m.width == 0
		oldTW := m.textWidth()
		m.width, m.height = msg.Width, msg.Height
		if first {
			if m.entry != nil {
				return m, m.load(m.entry, "", nil)
			}
			return m, nil
		}
		if m.textWidth() != oldTW {
			return m, m.rerender()
		}
		m.clamp()
		return m, nil

	case loadedMsg:
		if msg.seq != m.loadSeq {
			return m, nil
		}
		m.loading = false
		if msg.err != nil {
			m.setStatus("Error: " + msg.err.Error())
			if m.page == nil {
				m.err = msg.err
			}
			return m, nil
		}
		m.err = nil
		m.entry, m.doc, m.page = msg.entry, msg.doc, msg.page
		m.offset, m.selected = 0, -1
		m.matches, m.findQuery = nil, ""
		if msg.restore != nil {
			m.offset, m.selected = msg.restore.offset, msg.restore.selected
		} else if msg.fragment != "" {
			if ln := m.page.AnchorByID(msg.fragment); ln >= 0 {
				m.offset = ln
			}
		}
		m.clamp()
		return m, nil

	case rerenderMsg:
		if msg.seq != m.loadSeq || msg.err != nil {
			return m, nil
		}
		m.page = msg.page
		m.offset = int(msg.keepFraction * float64(len(m.page.Lines)))
		if m.findQuery != "" {
			m.matches = m.page.Find(m.findQuery)
		}
		m.clamp()
		return m, nil

	case indexProgressMsg:
		m.indexPct = int(msg)
		return m, waitIndex(m.indexCh)

	case indexDoneMsg:
		m.indexing = false
		if msg.err != nil {
			m.setStatus("Word index failed: " + msg.err.Error())
			return m, nil
		}
		if m.mode == modeSearch && strings.TrimSpace(m.input.Value()) != "" {
			return m, m.search(m.input.Value())
		}
		return m, nil

	case searchMsg:
		if msg.seq != m.searchSeq {
			return m, nil
		}
		m.results, m.searchErr = msg.results, msg.err
		if m.resCursor >= len(m.results) {
			m.resCursor = max(len(m.results)-1, 0)
		}
		return m, nil

	case tea.MouseMsg:
		return m.mouse(msg)

	case tea.KeyMsg:
		if msg.String() == "ctrl+c" {
			return m, tea.Quit
		}
		switch m.mode {
		case modeSearch:
			return m.keySearch(msg)
		case modeTOC:
			return m.keyTOC(msg)
		case modeFind:
			return m.keyFind(msg)
		case modeHelp:
			m.mode = modeRead
			return m, nil
		}
		return m.keyRead(msg)
	}
	return m, nil
}

func (m *model) clamp() {
	if m.page == nil {
		m.offset = 0
		return
	}
	maxOff := len(m.page.Lines) - m.bodyHeight()
	if maxOff < 0 {
		maxOff = 0
	}
	if m.offset > maxOff {
		m.offset = maxOff
	}
	if m.offset < 0 {
		m.offset = 0
	}
}

func (m *model) scroll(n int) {
	m.offset += n
	m.clamp()
}

// ensureVisible scrolls so that line ln is on screen (placed near the top third).
func (m *model) ensureVisible(ln int) {
	h := m.bodyHeight()
	if ln < m.offset || ln >= m.offset+h {
		m.offset = ln - h/3
		m.clamp()
	}
}

func (m *model) navigate(e *zim.Entry, fragment string) tea.Cmd {
	if m.entry != nil {
		m.back = append(m.back, histItem{entry: m.entry, offset: m.offset, selected: m.selected})
		if len(m.back) > 200 {
			m.back = m.back[1:]
		}
	}
	m.fwd = nil
	return m.load(e, fragment, nil)
}

func (m *model) goBack() tea.Cmd {
	if len(m.back) == 0 {
		m.setStatus("No previous page")
		return nil
	}
	h := m.back[len(m.back)-1]
	m.back = m.back[:len(m.back)-1]
	m.fwd = append(m.fwd, histItem{entry: m.entry, offset: m.offset, selected: m.selected})
	return m.restore(h)
}

func (m *model) goForward() tea.Cmd {
	if len(m.fwd) == 0 {
		m.setStatus("No next page")
		return nil
	}
	h := m.fwd[len(m.fwd)-1]
	m.fwd = m.fwd[:len(m.fwd)-1]
	m.back = append(m.back, histItem{entry: m.entry, offset: m.offset, selected: m.selected})
	return m.restore(h)
}

func (m *model) restore(h histItem) tea.Cmd {
	if m.entry != nil && h.entry.Index == m.entry.Index && m.page != nil {
		m.offset, m.selected = h.offset, h.selected
		m.clamp()
		return nil
	}
	return m.load(h.entry, "", &h)
}

func (m *model) follow(i int) tea.Cmd {
	if m.page == nil || i < 0 || i >= len(m.doc.Links) {
		return nil
	}
	l := m.doc.Links[i]
	switch {
	case l.External != "":
		m.setStatus("External link (offline): " + l.External)
		return nil
	case l.Target == "" || (m.entry != nil && l.Target == m.entry.Path):
		if l.Fragment == "" {
			return nil
		}
		ln := m.page.AnchorByID(l.Fragment)
		if ln < 0 {
			m.setStatus("Anchor not found: #" + l.Fragment)
			return nil
		}
		m.back = append(m.back, histItem{entry: m.entry, offset: m.offset, selected: m.selected})
		m.fwd = nil
		m.offset = ln
		m.clamp()
		return nil
	}
	e, err := m.a.FindContent(l.Target)
	if err != nil {
		m.setStatus("Not in this archive: " + l.Target)
		return nil
	}
	if r, err := e.Resolve(); err == nil && !strings.HasPrefix(r.MimeType(), "text/html") {
		m.setStatus(fmt.Sprintf("Media file %s (%s) — can't display in terminal", r.Path, r.MimeType()))
		return nil
	}
	return m.navigate(e, l.Fragment)
}

// nextLink selects the next/previous link in reading order, starting from
// the visible part of the page when the current selection is off screen.
func (m *model) nextLink(dir int) {
	if m.page == nil || len(m.page.Order) == 0 {
		return
	}
	order := m.page.Order
	h := m.bodyHeight()
	lineOf := func(k int) int { return m.page.LinkPos[order[k]].Line }
	pos := -1
	for k, i := range order {
		if i == m.selected {
			pos = k
			break
		}
	}
	if pos >= 0 && lineOf(pos) >= m.offset && lineOf(pos) < m.offset+h {
		pos += dir
	} else if dir > 0 {
		pos = len(order)
		for k := range order {
			if lineOf(k) >= m.offset {
				pos = k
				break
			}
		}
	} else {
		pos = -1
		for k := len(order) - 1; k >= 0; k-- {
			if lineOf(k) < m.offset+h {
				pos = k
				break
			}
		}
	}
	if pos < 0 || pos >= len(order) {
		return
	}
	m.selected = order[pos]
	m.ensureVisible(lineOf(pos))
}

func (m *model) sectionJump(dir int) {
	if m.page == nil {
		return
	}
	best := -1
	for i, a := range m.doc.Anchors {
		if a.Level == 0 || i >= len(m.page.AnchorLine) {
			continue
		}
		ln := m.page.AnchorLine[i]
		if ln < 0 {
			continue
		}
		if dir > 0 && ln > m.offset {
			best = ln
			break
		}
		if dir < 0 && ln < m.offset {
			best = ln
		}
	}
	if best >= 0 {
		m.offset = best
		m.clamp()
	} else if dir < 0 {
		m.offset = 0
	}
}

func (m *model) keyRead(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	h := m.bodyHeight()
	switch msg.String() {
	case "q":
		return m, tea.Quit
	case "j", "down", "ctrl+n", "ctrl+e":
		m.scroll(1)
	case "k", "up", "ctrl+p", "ctrl+y":
		m.scroll(-1)
	case " ", "pgdown", "ctrl+f":
		m.scroll(h - 2)
	case "b", "pgup":
		m.scroll(-(h - 2))
	case "d", "ctrl+d":
		m.scroll(h / 2)
	case "u", "ctrl+u":
		m.scroll(-h / 2)
	case "g", "home":
		m.offset = 0
	case "G", "end":
		m.offset = 1 << 30
		m.clamp()
	case "tab":
		m.nextLink(1)
	case "shift+tab":
		m.nextLink(-1)
	case "enter":
		if m.selected >= 0 {
			return m, m.follow(m.selected)
		}
	case "esc":
		m.selected = -1
		m.matches, m.findQuery = nil, ""
	case "left", "h", "backspace":
		return m, m.goBack()
	case "right", "l":
		return m, m.goForward()
	case "/", "s":
		m.mode = modeSearch
		m.input.SetValue("")
		m.results = nil
		m.resCursor = 0
		m.input.Focus()
		return m, tea.Batch(textinput.Blink, m.startIndex())
	case "t", "o":
		m.openTOC()
	case "]":
		m.sectionJump(1)
	case "[":
		m.sectionJump(-1)
	case "f", "ctrl+s":
		m.mode = modeFind
		m.findInput.SetValue("")
		m.findInput.Focus()
		return m, textinput.Blink
	case "n":
		m.findStep(1)
	case "N":
		m.findStep(-1)
	case "r":
		e, err := m.a.RandomArticle()
		if err != nil {
			m.setStatus("Error: " + err.Error())
			return m, nil
		}
		return m, m.navigate(e, "")
	case "m", "H":
		if e, err := m.a.MainPage(); err == nil {
			return m, m.navigate(e, "")
		}
	case "R":
		m.cfg.Options.HideRefs = !m.cfg.Options.HideRefs
		if m.cfg.Options.HideRefs {
			m.setStatus("References hidden")
		} else {
			m.setStatus("References shown")
		}
		return m, m.reconvert()
	case "i":
		if m.gfx.Mode == ImagesNone {
			m.setStatus("Images are off (start with --images blocks|kitty|sixel)")
			return m, nil
		}
		m.imagesOn = !m.imagesOn
		m.setStatus(map[bool]string{true: "Images on (" + m.gfx.Mode.String() + ")", false: "Images off"}[m.imagesOn])
		return m, m.rerender()
	case "I":
		m.cfg.Options.HideImages = !m.cfg.Options.HideImages
		return m, m.reconvert()
	case "S":
		cur := 0
		for i, s := range render.StyleNames {
			if s == m.cfg.Style {
				cur = i
			}
		}
		m.cfg.Style = render.StyleNames[(cur+1)%len(render.StyleNames)]
		m.setStatus("Style: " + m.cfg.Style)
		return m, m.rerender()
	case "U":
		cur := 0
		for i, s := range render.LinkStyles {
			if s == m.cfg.Links {
				cur = i
			}
		}
		m.cfg.Links = render.LinkStyles[(cur+1)%len(render.LinkStyles)]
		m.setStatus("Links: " + m.cfg.Links)
		return m, nil
	case "w":
		if m.cfg.MaxWidth > 0 {
			m.cfg.MaxWidth = 0
			m.setStatus("Full width")
		} else {
			m.cfg.MaxWidth = 100
			m.setStatus("Width limited to 100 columns")
		}
		return m, m.rerender()
	case "?":
		m.mode = modeHelp
	}
	return m, nil
}

func (m *model) findStep(dir int) {
	if len(m.matches) == 0 {
		if m.findQuery != "" {
			m.setStatus("No matches for “" + m.findQuery + "”")
		}
		return
	}
	// next match strictly after (before) the current offset
	idx := -1
	if dir > 0 {
		for i, ln := range m.matches {
			if ln > m.offset+m.bodyHeight()/3 {
				idx = i
				break
			}
		}
		if idx < 0 {
			idx = 0
			m.setStatus("Search wrapped to top")
		}
	} else {
		for i := len(m.matches) - 1; i >= 0; i-- {
			if m.matches[i] < m.offset+m.bodyHeight()/3 {
				idx = i
				break
			}
		}
		if idx < 0 {
			idx = len(m.matches) - 1
			m.setStatus("Search wrapped to bottom")
		}
	}
	m.matchIdx = idx
	m.offset = m.matches[idx] - m.bodyHeight()/3
	m.clamp()
}

func (m *model) keyFind(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.mode = modeRead
		return m, nil
	case "enter":
		m.mode = modeRead
		m.findQuery = strings.TrimSpace(m.findInput.Value())
		if m.page != nil && m.findQuery != "" {
			m.matches = m.page.Find(m.findQuery)
			m.matchIdx = -1
			// first match at/after current view
			for i, ln := range m.matches {
				if ln >= m.offset {
					m.matchIdx = i
					break
				}
			}
			if len(m.matches) == 0 {
				m.setStatus("No matches for “" + m.findQuery + "”")
			} else {
				if m.matchIdx < 0 {
					m.matchIdx = 0
				}
				m.offset = m.matches[m.matchIdx] - m.bodyHeight()/3
				m.clamp()
				m.setStatus(fmt.Sprintf("%d lines match — n/N for next/previous", len(m.matches)))
			}
		}
		return m, nil
	}
	var cmd tea.Cmd
	m.findInput, cmd = m.findInput.Update(msg)
	return m, cmd
}

func (m *model) keySearch(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.mode = modeRead
		m.input.Blur()
		return m, nil
	case "up", "ctrl+p", "ctrl+k", "shift+tab":
		if m.resCursor > 0 {
			m.resCursor--
		}
		return m, nil
	case "down", "ctrl+n", "ctrl+j", "tab":
		if m.resCursor < len(m.results)-1 {
			m.resCursor++
		}
		return m, nil
	case "enter":
		q := strings.TrimSpace(m.input.Value())
		var e *zim.Entry
		if len(m.results) > 0 {
			e = m.results[m.resCursor]
		} else if q != "" {
			// maybe results haven't arrived yet: search synchronously
			if res, err := m.a.Search(q, 1); err == nil && len(res) > 0 {
				e = res[0]
			} else if x, err := m.a.FindContent(strings.ReplaceAll(q, " ", "_")); err == nil {
				e = x
			}
		}
		if e == nil {
			m.setStatus("Nothing found for “" + q + "”")
			return m, nil
		}
		m.mode = modeRead
		m.input.Blur()
		return m, m.navigate(e, "")
	}
	old := m.input.Value()
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	if v := m.input.Value(); v != old {
		m.resCursor = 0
		if strings.TrimSpace(v) == "" {
			m.searchSeq++
			m.results = nil
			return m, cmd
		}
		return m, tea.Batch(cmd, m.search(v))
	}
	return m, cmd
}

func (m *model) openTOC() {
	if m.page == nil {
		return
	}
	m.toc = m.toc[:0]
	cur := 0
	for i, a := range m.doc.Anchors {
		if a.Level == 0 || i >= len(m.page.AnchorLine) || m.page.AnchorLine[i] < 0 {
			continue
		}
		if m.page.AnchorLine[i] <= m.offset {
			cur = len(m.toc)
		}
		m.toc = append(m.toc, i)
	}
	if len(m.toc) == 0 {
		m.setStatus("This article has no sections")
		return
	}
	m.tocCursor = cur
	m.mode = modeTOC
}

func (m *model) keyTOC(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc", "q", "t", "o":
		m.mode = modeRead
	case "up", "k", "ctrl+p", "shift+tab":
		if m.tocCursor > 0 {
			m.tocCursor--
		}
	case "down", "j", "ctrl+n", "tab":
		if m.tocCursor < len(m.toc)-1 {
			m.tocCursor++
		}
	case "g", "home":
		m.tocCursor = 0
	case "G", "end":
		m.tocCursor = len(m.toc) - 1
	case "enter", "l", "right":
		m.mode = modeRead
		if m.tocCursor < len(m.toc) {
			m.offset = m.page.AnchorLine[m.toc[m.tocCursor]]
			m.clamp()
		}
	}
	return m, nil
}

func (m *model) mouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	switch m.mode {
	case modeSearch:
		switch msg.Button {
		case tea.MouseButtonWheelUp:
			if m.resCursor > 0 {
				m.resCursor--
			}
		case tea.MouseButtonWheelDown:
			if m.resCursor < len(m.results)-1 {
				m.resCursor++
			}
		}
		return m, nil
	case modeTOC:
		switch msg.Button {
		case tea.MouseButtonWheelUp:
			if m.tocCursor > 0 {
				m.tocCursor--
			}
		case tea.MouseButtonWheelDown:
			if m.tocCursor < len(m.toc)-1 {
				m.tocCursor++
			}
		}
		return m, nil
	case modeRead:
	default:
		return m, nil
	}
	switch msg.Button {
	case tea.MouseButtonWheelUp:
		m.scroll(-3)
	case tea.MouseButtonWheelDown:
		m.scroll(3)
	case tea.MouseButtonBackward:
		return m, m.goBack()
	case tea.MouseButtonForward:
		return m, m.goForward()
	case tea.MouseButtonLeft:
		if msg.Action != tea.MouseActionRelease || m.page == nil {
			return m, nil
		}
		ln := m.offset + msg.Y - 1
		col := msg.X - m.leftPad()
		if i := m.page.LinkAt(ln, col); i >= 0 {
			m.selected = i
			return m, m.follow(i)
		}
	}
	return m, nil
}

// ---------- view ----------

func (m *model) View() string {
	if m.width == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(m.headerView())
	b.WriteString("\n")
	m.sixel = ""
	switch m.mode {
	case modeSearch:
		b.WriteString(m.searchView())
	case modeTOC:
		b.WriteString(m.tocView())
	case modeHelp:
		b.WriteString(m.helpView())
	default:
		b.WriteString(m.bodyView())
	}
	b.WriteString("\n")
	// Sixel pictures are drawn last (from the start of the footer line, with
	// the cursor saved and restored) so repainted body lines can't erase them.
	b.WriteString(m.sixel)
	b.WriteString(m.footerView())
	return b.String()
}

func (m *model) headerView() string {
	badge := m.styles.badge.Render(m.zimTitle)
	title := ""
	if m.doc != nil {
		title = m.doc.Title
	} else if m.entry != nil {
		title = m.entry.Title()
	}
	right := ""
	if m.loading {
		right = "loading… "
	} else if m.page != nil {
		total := len(m.page.Lines)
		h := m.bodyHeight()
		pct := 100
		if total > h {
			pct = m.offset * 100 / (total - h)
		}
		right = fmt.Sprintf("%3d%% ", pct)
	}
	avail := m.width - lipgloss.Width(badge) - lipgloss.Width(right) - 2
	if avail < 0 {
		avail = 0
	}
	title = xansi.Truncate(title, avail, "…")
	mid := m.styles.headerTitle.Render(title)
	gap := m.width - lipgloss.Width(badge) - lipgloss.Width(mid) - lipgloss.Width(right)
	if gap < 0 {
		gap = 0
	}
	return badge + mid + m.styles.header.Render(strings.Repeat(" ", gap)+right)
}

func (m *model) bodyView() string {
	h := m.bodyHeight()
	lines := make([]string, 0, h)
	if m.page == nil {
		msg := "Loading…"
		if m.err != nil {
			msg = m.styles.err.Render("Error: " + m.err.Error())
		}
		lines = append(lines, "", "  "+msg)
	} else {
		pad := strings.Repeat(" ", m.leftPad())
		for _, l := range m.page.Display(m.offset, m.offset+h, m.selected, m.cfg.Links, m.cfg.Style) {
			if m.findQuery != "" {
				l = render.Highlight(l, m.findQuery)
			}
			lines = append(lines, pad+l)
		}
	}
	for len(lines) < h {
		lines = append(lines, "")
	}
	if m.page != nil && m.imagesOn {
		m.sixel = m.imageRows(lines, strings.Repeat(" ", m.leftPad()))
	}
	return strings.Join(lines, "\n")
}

func (m *model) hint(pairs ...string) string {
	var parts []string
	for i := 0; i+1 < len(pairs); i += 2 {
		parts = append(parts, m.styles.key.Render(pairs[i])+" "+m.styles.dim.Render(pairs[i+1]))
	}
	return strings.Join(parts, m.styles.dim.Render(" · "))
}

func (m *model) footerView() string {
	var s string
	switch m.mode {
	case modeFind:
		s = m.findInput.View()
	case modeSearch:
		s = m.hint("↑↓", "select", "enter", "open", "esc", "cancel")
	case modeTOC:
		s = m.hint("↑↓", "select", "enter", "jump", "esc", "close")
	case modeHelp:
		s = m.styles.dim.Render("press any key to close help")
	default:
		switch {
		case m.status != "" && time.Now().Before(m.statusUntil):
			s = m.status
		case m.selected >= 0 && m.doc != nil && m.selected < len(m.doc.Links):
			l := m.doc.Links[m.selected]
			var target string
			switch {
			case l.External != "":
				target = "🌐 " + l.External
			case l.Target == "":
				target = "#" + l.Fragment
			default:
				target = strings.ReplaceAll(l.Target, "_", " ")
				if l.Fragment != "" {
					target += " #" + l.Fragment
				}
			}
			s = m.styles.key.Render("→ ") + target + m.styles.dim.Render("   (enter to open)")
		default:
			s = m.hint("tab", "links", "enter", "open", "←", "back", "/", "search", "t", "contents", "f", "find", "r", "random", "?", "help", "q", "quit")
		}
	}
	return xansi.Truncate(" "+s, m.width, "…")
}

func (m *model) searchView() string {
	h := m.bodyHeight()
	w := min(m.width-4, 90)
	m.input.Width = w - 6
	var lines []string
	hint := "  (any words of the title)"
	switch {
	case m.indexing:
		hint = fmt.Sprintf("  (title prefix only · indexing words %d%%)", m.indexPct)
	case !m.a.HasWordIndex():
		hint = "  (title prefix)"
	}
	lines = append(lines, m.styles.key.Render("Search")+m.styles.dim.Render(hint))
	lines = append(lines, m.input.View())
	lines = append(lines, m.styles.dim.Render(strings.Repeat("─", w-2)))
	if m.searchErr != nil {
		lines = append(lines, m.styles.err.Render(m.searchErr.Error()))
	}
	if len(m.results) == 0 && strings.TrimSpace(m.input.Value()) != "" {
		lines = append(lines, m.styles.dim.Render("  no matching titles"))
	}
	maxItems := h - len(lines) - 2
	startIdx := 0
	if m.resCursor >= maxItems {
		startIdx = m.resCursor - maxItems + 1
	}
	for i := startIdx; i < len(m.results) && i < startIdx+maxItems; i++ {
		e := m.results[i]
		text := e.Title()
		extra := ""
		if e.IsRedirect() {
			if t, err := e.Resolve(); err == nil && t.Title() != e.Title() {
				extra = "  → " + t.Title()
			}
		}
		line := xansi.Truncate(text+extra, w-4, "…")
		if i == m.resCursor {
			lines = append(lines, m.styles.sel.Render(" "+padRight(line, w-4)+" "))
		} else {
			t := xansi.Truncate(text, w-4, "…")
			rest := ""
			if extra != "" && lipgloss.Width(t) < w-4 {
				rest = m.styles.redirect.Render(xansi.Truncate(extra, w-4-lipgloss.Width(t), "…"))
			}
			lines = append(lines, " "+t+rest)
		}
	}
	box := m.styles.box.Width(w).Render(strings.Join(lines, "\n"))
	return lipgloss.Place(m.width, h, lipgloss.Center, lipgloss.Top, box)
}

func padRight(s string, w int) string {
	if d := w - lipgloss.Width(s); d > 0 {
		return s + strings.Repeat(" ", d)
	}
	return s
}

func (m *model) tocView() string {
	h := m.bodyHeight()
	w := min(m.width-4, 80)
	var lines []string
	lines = append(lines, m.styles.key.Render("Contents"))
	maxItems := h - 4
	startIdx := 0
	if m.tocCursor >= maxItems {
		startIdx = m.tocCursor - maxItems + 1
	}
	for i := startIdx; i < len(m.toc) && i < startIdx+maxItems; i++ {
		a := m.doc.Anchors[m.toc[i]]
		ind := strings.Repeat("  ", max(a.Level-2, 0))
		line := xansi.Truncate(ind+a.Title, w-4, "…")
		if i == m.tocCursor {
			lines = append(lines, m.styles.sel.Render(" "+padRight(line, w-4)+" "))
		} else {
			lines = append(lines, " "+line)
		}
	}
	box := m.styles.box.Width(w).Render(strings.Join(lines, "\n"))
	return lipgloss.Place(m.width, h, lipgloss.Center, lipgloss.Top, box)
}

func (m *model) helpView() string {
	rows := [][2]string{
		{"j/k ↑/↓", "scroll line"},
		{"space/b  PgDn/PgUp", "scroll page"},
		{"d/u", "half page down/up"},
		{"g/G", "top / bottom"},
		{"[ / ]", "previous / next section"},
		{"tab / shift+tab", "select next / previous link"},
		{"enter, click", "open selected link"},
		{"← h backspace", "back"},
		{"→ l", "forward"},
		{"/ s", "search article titles"},
		{"t o", "table of contents"},
		{"f", "find in page (n/N next/prev)"},
		{"r", "random article"},
		{"m", "main page"},
		{"R", "toggle references"},
		{"i", "toggle pictures"},
		{"I", "toggle image captions (and pictures)"},
		{"S", "cycle color style"},
		{"U", "toggle link underline"},
		{"w", "toggle width limit"},
		{"esc", "clear selection / search highlight"},
		{"q ctrl+c", "quit"},
	}
	var lines []string
	lines = append(lines, m.styles.key.Render("Keys"), "")
	for _, r := range rows {
		lines = append(lines, m.styles.key.Render(padRight(r[0], 22))+r[1])
	}
	lines = append(lines, "", m.styles.dim.Render(fmt.Sprintf("%s · %d articles", filepath.Base(m.cfg.File), m.a.ArticleCount())))
	box := m.styles.box.Render(strings.Join(lines, "\n"))
	return lipgloss.Place(m.width, m.bodyHeight(), lipgloss.Center, lipgloss.Center, box)
}
