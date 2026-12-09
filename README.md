# zimreader

A terminal reader for offline Wikipedia (and other [Kiwix](https://kiwix.org) ZIM archives).
It renders articles as styled Markdown with [glamour](https://github.com/charmbracelet/glamour),
the engine behind glow.

- **Pure Go, zero C dependencies**: one static binary for Linux, macOS, Windows and FreeBSD
  on amd64/arm64 (plus 32-bit ARM, e.g. a Raspberry Pi).
- **Built-in ZIM parser**: zstd and xz clusters, extended clusters, old (`A/`) and new (`C/`) namespace layouts.
  Opens a 127 GB English Wikipedia instantly with low memory use. Only the clusters it needs get decompressed (LRU cache).
- **Wikipedia-aware rendering**: infoboxes become key/value tables, references become superscripts (¹²) and can be followed,
  math is converted from TeX to Unicode (`x = (-b±√(b²-4ac))/2a`), and figure captions are kept.
  Navboxes, edit links and maintenance banners are dropped. Very wide tables are shown one line per row.
- **Pictures**: figure thumbnails and the infobox lead image are drawn inline, using the kitty graphics protocol
  (kitty, Ghostty), sixel (WezTerm, foot, Konsole, xterm, Windows Terminal, iTerm2, mlterm), or colored half
  blocks everywhere else. They load in the background as you scroll.
- **Search by any word of the title**: `torvalds` finds *Linus Torvalds*, `capek` finds *Karel Čapek*
  (case- and diacritics-insensitive, word prefixes, all words must match). Popular articles rank first.
- **Navigation**: select links with Tab or the mouse, back/forward history, search as you type,
  table of contents, find in page, random article.

## Usage

```sh
zimreader                                  # finds *.zim in $ZIM_PATH, ., ./zim, ../zim, ~/zim
zimreader wikipedia_en_all_maxi.zim         # opens the main page
zimreader wikipedia_en_all_maxi.zim Prague  # opens an article (title, path or prefix)
zimreader --random ../zim/wikipedia_cs_all_maxi_2026-09.zim

# non-interactive
zimreader --dump  FILE "Linux" | less -R    # rendered article to stdout (plain text when piped)
zimreader --dump --markdown FILE "Linux"    # the converted Markdown
zimreader --search "linux ker" FILE         # title search
zimreader --index FILE                      # build the word index ahead of time
zimreader --info FILE                       # archive metadata
```

Flags: `--style auto|plain|dark|light|dracula|tokyo-night|pink|ascii|notty`, `--width N` (max text width, default 100,
0 = full terminal), `--links color|underline` (default `color`: links keep the style's link color, no underline),
`--images auto|kitty|sixel|blocks|none`, `--no-refs`, `--no-images` (no pictures or captions), `--no-mouse` (gives terminal text selection back; most terminals
also let you select with Shift+drag while mouse mode is on).

### Keys

| Key | Action |
| --- | --- |
| `j`/`k`, `↑`/`↓`, wheel | scroll |
| `space`/`b`, `PgDn`/`PgUp`, `d`/`u` | page / half page |
| `g`/`G` | top / bottom |
| `[` / `]` | previous / next section |
| `t` | table of contents |
| `Tab` / `Shift+Tab` | select next / previous link (starts from what's on screen) |
| `Enter`, click | open link (footnote links jump within the page) |
| `←` `h` `Backspace` / `→` `l` | back / forward |
| `/` or `s` | search titles as you type (by any words once the word index exists) |
| `f`, then `n` / `N` | find in page, next / previous match |
| `r` / `m` | random article / main page |
| `i` / `I` | toggle pictures / pictures and captions |
| `R` | toggle references |
| `S` / `w` | cycle color style / toggle width limit |
| `U` | toggle link underline |
| `?` | help |
| `q` | quit |

## Pictures

`--images auto` (the default) picks the best method the terminal supports:

| Mode | Terminals | How it works |
| --- | --- | --- |
| `kitty` | kitty, Ghostty (detected via `TERM`, `KITTY_WINDOW_ID`, `TERM_PROGRAM`) | Each picture is sent once as a *virtual placement*. The page then contains Unicode placeholder cells (U+10EEEE plus row/column diacritics, colored with the image id), so pictures scroll and get covered by overlays exactly like text. |
| `sixel` | terminals whose device attributes report sixel; WezTerm, foot, Windows Terminal, iTerm2 and mlterm only when the terminal doesn't answer the query | Image rows are left blank. After each frame, the visible part of each picture is encoded and drawn from the footer line, with the cursor saved and restored around it. Pictures that are partly scrolled off are cropped. |
| `blocks` | everything else | Two pixels per cell drawn with `▀` in 24-bit color (or 256 colors without `COLORTERM=truecolor`). Low resolution, but it works anywhere. |

Inside tmux, kitty sequences are wrapped in tmux passthrough (needs `set -g allow-passthrough on`). Sixel needs a
tmux built with sixel support (3.4+) and an outer terminal that tmux knows has sixel (`client_termfeatures`; add it
with `set -as terminal-features ',xterm*:sixel'` if needed). Otherwise `--images auto` uses half blocks. The cell size in pixels comes from `TIOCGWINSZ` or a `CSI 16 t` query, which
sixel needs to line pictures up with the text.

Pictures are about one column per 8 CSS pixels wide (Wikipedia thumbnails are 200–300 px), keep their aspect ratio, and
are capped at two thirds of the screen height. Transparent images are composited on white, as on Wikipedia, so
diagrams stay readable on dark backgrounds.

## Word index

The ZIM's own title list is sorted, so on its own it can only match the beginning of a title. To match any word,
zimreader builds a small index of title words the first time you open search (or with `--index`) and stores it
in the user cache directory (`~/.cache/zimreader/<zim-uuid>.words` on Linux). Prefix search works while it builds.

| Archive | Build time | Index size | Peak memory |
| --- | --- | --- | --- |
| Czech Wikipedia (10 GB) | 1 s | 11 MB | ~85 MB |
| English Wikipedia (127 GB) | 14 s | 188 MB | ~700 MB |

Words are lower-cased and stripped of diacritics. For each word, the articles are ordered by how many redirects point to
them (a decent popularity signal) and by title length. A query reads the posting list of its rarest word, intersects it
with the others, and ranks exact word matches above prefix matches. Searches take about 15–25 ms.

## Building

Requires Go ≥ 1.25 (only to build; the binaries have no runtime dependencies).

```sh
make build      # ./zimreader for this machine
make test       # vet + tests (ZIM integration tests use ../zim/*.zim or $ZIM_TEST_FILE)
make dist       # cross-compiles all platforms into dist/
```

Or by hand: `CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags '-s -w' .`

## Layout

```
zim/        ZIM format reader: header, dirents, clusters (zstd/xz), path lookup, title search, word index
render/     HTML → Markdown converter (Wikipedia-specific), TeX → Unicode, glamour rendering and
            link/anchor indexing
tui/        bubbletea UI: reader, search, contents, find, file picker
internal/stress/  renders N random articles and checks timing and link integrity
```

### How link selection works

Glamour renders Markdown to ANSI text and gives no positions back, so before rendering the converter wraps every link as
`U+206A <index> U+206A text U+206B`. The index is written in base 4 using the zero-width format characters
U+206D–U+206F and U+FFF9. These characters have zero width for both go-runewidth and x/ansi, so word wrapping and
table layout are unaffected, and they never occur in real articles. After rendering, the page is scanned once to find
each link's line and column. Display swaps the markers for the link style (underline or just color) or reverse video. Headings and footnotes get the
same treatment (U+206C) so the table of contents and footnote jumps know where to go.

## Limitations

- Search covers titles only, not article text. The ZIM full-text index is a Xapian database, which has no pure-Go reader.
- Pictures inside tables and galleries, and SVG files, aren't drawn (their captions are). `--dump` prints text only.
- The archives only contain thumbnails, so pictures can't be shown larger than on the Wikipedia page.
- External links are shown but can't be opened, since everything is offline.
