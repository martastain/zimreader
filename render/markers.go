package render

import (
	"strings"
	"unicode/utf8"
)

// markDigits are the zero-width characters used as base-4 digits.
var markDigits = [4]rune{'⁭', '⁮', '⁯', '￹'}

func digitValue(r rune) int {
	for i, d := range markDigits {
		if d == r {
			return i
		}
	}
	return -1
}

// markOpen returns delim + base-4 encoded n + delim.
func markOpen(delim rune, n int) string {
	var digits []rune
	if n == 0 {
		digits = []rune{markDigits[0]}
	}
	for n > 0 {
		digits = append([]rune{markDigits[n%4]}, digits...)
		n /= 4
	}
	return string(delim) + string(digits) + string(delim)
}

// decodeMark parses an index starting at s[i:], immediately after the
// opening delimiter. It returns the index and the position after the closing
// delimiter, or ok=false if the sequence is malformed (e.g. truncated).
func decodeMark(s string, i int, delim rune) (n, next int, ok bool) {
	digits := 0
	for i < len(s) {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == delim {
			return n, i + size, digits > 0
		}
		v := digitValue(r)
		if v < 0 {
			return 0, i, false
		}
		n = n*4 + v
		digits++
		i += size
	}
	return 0, i, false
}

func isMarker(r rune) bool {
	return r == LinkStart || r == LinkEnd || r == AnchorMark || r == ImageMark || digitValue(r) >= 0
}

func stripMarkers(s string) string {
	if !strings.ContainsFunc(s, isMarker) {
		return s
	}
	return strings.Map(func(r rune) rune {
		if isMarker(r) {
			return -1
		}
		return r
	}, s)
}
