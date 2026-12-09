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
0 = full terminal), `--no-refs`, `--no-images`, `--no-mouse` (gives terminal text selection back; most terminals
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
| `R` / `I` | toggle references / image captions |
| `S` / `w` | cycle color style / toggle width limit |
| `?` | help |
| `q` | quit |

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
each link's line and column. Display swaps the markers for underline or reverse video. Headings and footnotes get the
same treatment (U+206C) so the table of contents and footnote jumps know where to go.

## Limitations

- Search covers titles only, not article text. The ZIM full-text index is a Xapian database, which has no pure-Go reader.
- Images aren't displayed; only their captions are shown.
- External links are shown but can't be opened, since everything is offline.
