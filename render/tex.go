package render

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// texToUnicode makes a best-effort conversion of simple LaTeX (as used in
// Wikipedia math alt text) to readable Unicode. Anything it cannot handle is
// left as-is, which is still readable to most people who know some TeX.
func texToUnicode(tex string) string {
	s := strings.TrimSpace(tex)
	// Unwrap {\displaystyle ...} / {\textstyle ...}
	for _, p := range []string{`{\displaystyle`, `{\textstyle`, `{\scriptstyle`} {
		if strings.HasPrefix(s, p) && strings.HasSuffix(s, "}") {
			s = strings.TrimSpace(s[len(p) : len(s)-1])
		}
	}
	s = strings.NewReplacer(`\,`, " ", `\;`, " ", `\:`, " ", `\!`, "", `\quad`, "  ", `\qquad`, "    ",
		`\left`, "", `\right`, "", `\bigl`, "", `\bigr`, "", `\Bigl`, "", `\Bigr`, "", `\big`, "", `\Big`, "",
		`\{`, "{", `\}`, "}", `\%`, "%", `\&`, "&", `\#`, "#", `\_`, "_", `~`, " ").Replace(s)

	// environments (aligned, cases, matrix…): flatten rows
	s = envRe.ReplaceAllString(s, "")
	s = rowSepRe.ReplaceAllString(s, "; ")
	s = strings.ReplaceAll(s, "&", "")
	s = expandArgs(s)
	// font/text commands: keep contents
	s = textCmdRe.ReplaceAllString(s, "$1")
	s = mathbbRe.ReplaceAllStringFunc(s, func(m string) string {
		c := mathbbRe.FindStringSubmatch(m)[1]
		if r, ok := blackboard[c]; ok {
			return r
		}
		return c
	})

	// symbols, longest names first via regexp with word boundary
	s = cmdRe.ReplaceAllStringFunc(s, func(m string) string {
		if r, ok := texSymbols[m[1:]]; ok {
			if r == m[1:] { // function names like \sin: keep them separated
				return " " + r + " "
			}
			return r
		}
		return m
	})

	// super/subscripts: ^{..}, ^x, _{..}, _x
	s = scriptRe.ReplaceAllStringFunc(s, func(m string) string {
		table := superscripts
		fb := "^"
		if m[0] == '_' {
			table, fb = subscripts, "_"
		}
		body := m[1:]
		if strings.HasPrefix(body, "{") {
			body = strings.TrimSpace(body[1 : len(body)-1])
		}
		if r := toScriptStrict(body, table); r != "" {
			return r
		}
		if len([]rune(body)) == 1 {
			return fb + body
		}
		return fb + "(" + body + ")"
	})
	// drop remaining grouping braces
	s = strings.NewReplacer("{", "", "}", "").Replace(s)
	s = regexp.MustCompile(`\s+`).ReplaceAllString(s, " ")
	s = funcParenRe.ReplaceAllString(s, "$1(")
	return normalizeSpaces(strings.TrimSpace(s))
}

func paren(s string) string {
	s = strings.TrimSpace(s)
	if len([]rune(s)) <= 1 || simpleRe.MatchString(s) || (strings.HasPrefix(s, "(") && strings.HasSuffix(s, ")") && strings.Count(s, "(") == 1) {
		return s
	}
	return "(" + s + ")"
}

var (
	simpleRe    = regexp.MustCompile(`^[\pL\pN\\]+$`)
	envRe       = regexp.MustCompile(`\\(?:begin|end)\s*\{[a-z*]+\}(?:\{[^{}]*\})?`)
	rowSepRe    = regexp.MustCompile(`\\\\(?:\[[^\]]*\])?`)
	textCmdRe   = regexp.MustCompile(`\\(?:text|mathrm|mathit|mathbf|mathsf|mathtt|operatorname|boldsymbol|mbox|textbf|textit|bf|rm|it)\s*\{([^{}]*)\}`)
	mathbbRe    = regexp.MustCompile(`\\mathbb\s*\{?([A-Za-z])\}?`)
	cmdRe       = regexp.MustCompile(`\\[A-Za-z]+`)
	funcParenRe = regexp.MustCompile(`\b(sin|cos|tan|log|ln|exp|lim|max|min|det|gcd|arcsin|arccos|arctan|sinh|cosh|tanh) \(`)
	scriptRe    = regexp.MustCompile(`[\^_](\{[^{}]*\}|[^\s{}\\])`)
)

var blackboard = map[string]string{"N": "ℕ", "Z": "ℤ", "Q": "ℚ", "R": "ℝ", "C": "ℂ", "P": "ℙ", "H": "ℍ"}

var texSymbols = map[string]string{
	"alpha": "α", "beta": "β", "gamma": "γ", "delta": "δ", "epsilon": "ϵ", "varepsilon": "ε", "zeta": "ζ",
	"eta": "η", "theta": "θ", "vartheta": "ϑ", "iota": "ι", "kappa": "κ", "lambda": "λ", "mu": "μ", "nu": "ν",
	"xi": "ξ", "pi": "π", "varpi": "ϖ", "rho": "ρ", "varrho": "ϱ", "sigma": "σ", "varsigma": "ς", "tau": "τ",
	"upsilon": "υ", "phi": "ϕ", "varphi": "φ", "chi": "χ", "psi": "ψ", "omega": "ω",
	"Gamma": "Γ", "Delta": "Δ", "Theta": "Θ", "Lambda": "Λ", "Xi": "Ξ", "Pi": "Π", "Sigma": "Σ",
	"Upsilon": "Υ", "Phi": "Φ", "Psi": "Ψ", "Omega": "Ω",
	"times": "×", "cdot": "·", "cdots": "⋯", "ldots": "…", "dots": "…", "div": "÷", "pm": "±", "mp": "∓",
	"le": "≤", "leq": "≤", "ge": "≥", "geq": "≥", "neq": "≠", "ne": "≠", "approx": "≈", "equiv": "≡",
	"sim": "∼", "simeq": "≃", "cong": "≅", "propto": "∝", "ll": "≪", "gg": "≫",
	"infty": "∞", "partial": "∂", "nabla": "∇", "sum": "∑", "prod": "∏", "int": "∫", "iint": "∬",
	"oint": "∮", "in": "∈", "notin": "∉", "ni": "∋", "subset": "⊂", "supset": "⊃", "subseteq": "⊆",
	"supseteq": "⊇", "cup": "∪", "cap": "∩", "emptyset": "∅", "varnothing": "∅", "forall": "∀",
	"exists": "∃", "neg": "¬", "lnot": "¬", "land": "∧", "wedge": "∧", "lor": "∨", "vee": "∨",
	"to": "→", "rightarrow": "→", "leftarrow": "←", "Rightarrow": "⇒", "Leftarrow": "⇐",
	"leftrightarrow": "↔", "Leftrightarrow": "⇔", "iff": "⇔", "implies": "⇒", "mapsto": "↦",
	"uparrow": "↑", "downarrow": "↓", "circ": "∘", "bullet": "•", "star": "⋆", "ast": "∗",
	"oplus": "⊕", "otimes": "⊗", "perp": "⊥", "parallel": "∥", "angle": "∠", "degree": "°",
	"hbar": "ℏ", "ell": "ℓ", "Re": "ℜ", "Im": "ℑ", "aleph": "ℵ", "prime": "′",
	"langle": "⟨", "rangle": "⟩", "lfloor": "⌊", "rfloor": "⌋", "lceil": "⌈", "rceil": "⌉",
	"vert": "|", "Vert": "‖", "mid": "|", "setminus": "∖", "therefore": "∴", "because": "∵",
	"sin": "sin", "cos": "cos", "tan": "tan", "log": "log", "ln": "ln", "exp": "exp", "lim": "lim",
	"max": "max", "min": "min", "sup": "sup", "inf": "inf", "det": "det", "deg": "deg", "gcd": "gcd",
	"arcsin": "arcsin", "arccos": "arccos", "arctan": "arctan", "sinh": "sinh", "cosh": "cosh", "tanh": "tanh",
	"displaystyle": "", "textstyle": "", "limits": "", "nolimits": "",
}

// readArg reads one TeX argument starting at i: a balanced {group}, a
// \command, or a single character. It returns the argument and the index
// after it.
func readArg(s string, i int) (string, int) {
	for i < len(s) && s[i] == ' ' {
		i++
	}
	if i >= len(s) {
		return "", i
	}
	switch s[i] {
	case '{':
		depth := 0
		for j := i; j < len(s); j++ {
			switch s[j] {
			case '{':
				depth++
			case '}':
				depth--
				if depth == 0 {
					return s[i+1 : j], j + 1
				}
			}
		}
		return s[i+1:], len(s)
	case '\\':
		j := i + 1
		for j < len(s) && (s[j] >= 'a' && s[j] <= 'z' || s[j] >= 'A' && s[j] <= 'Z') {
			j++
		}
		if j == i+1 && j < len(s) {
			j++
		}
		return s[i:j], j
	}
	_, size := utf8.DecodeRuneInString(s[i:])
	return s[i : i+size], i + size
}

// expandArgs rewrites \frac{a}{b}, \sqrt{x} and \sqrt[n]{x} recursively.
func expandArgs(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] != '\\' {
			b.WriteByte(s[i])
			i++
			continue
		}
		rest := s[i:]
		switch {
		case strings.HasPrefix(rest, `\frac`), strings.HasPrefix(rest, `\dfrac`), strings.HasPrefix(rest, `\tfrac`):
			j := i + strings.Index(rest, "frac") + 4
			num, j := readArg(s, j)
			den, j := readArg(s, j)
			b.WriteString(paren(expandArgs(num)) + "/" + paren(expandArgs(den)))
			i = j
		case strings.HasPrefix(rest, `\sqrt`) && !strings.HasPrefix(rest, `\sqrtsign`):
			j := i + 5
			idx := ""
			for j < len(s) && s[j] == ' ' {
				j++
			}
			if j < len(s) && s[j] == '[' {
				if k := strings.IndexByte(s[j:], ']'); k > 0 {
					idx = s[j+1 : j+k]
					j += k + 1
				}
			}
			arg, j := readArg(s, j)
			root := "√"
			switch idx {
			case "3":
				root = "∛"
			case "4":
				root = "∜"
			case "":
			default:
				root = idx + "√"
			}
			inner := expandArgs(arg)
			if len([]rune(strings.TrimSpace(inner))) <= 1 {
				b.WriteString(root + strings.TrimSpace(inner))
			} else {
				b.WriteString(root + "(" + strings.TrimSpace(inner) + ")")
			}
			i = j
		default:
			b.WriteByte(s[i])
			i++
		}
	}
	return b.String()
}

const relations = "=≤≥≠≈≡∼≃≅∝≪≫→←⇒⇐↔⇔↦∈∉⊂⊃⊆⊇<>"

// normalizeSpaces drops spaces next to operators and brackets (TeX spacing
// is insignificant), keeps them between words, and puts single spaces
// around relations.
func normalizeSpaces(s string) string {
	rs := []rune(s)
	isWord := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }
	var out []rune
	for i, r := range rs {
		if r == ' ' {
			if i == 0 || i == len(rs)-1 {
				continue
			}
			prev, next := rs[i-1], rs[i+1]
			if !(isWord(prev) || prev == ')' || prev == ',' || prev == ';') || !(isWord(next) || next == '(') {
				continue
			}
			if len(out) > 0 && out[len(out)-1] == ' ' {
				continue
			}
		}
		out = append(out, r)
	}
	var b strings.Builder
	for i, r := range out {
		if strings.ContainsRune(relations, r) {
			if i > 0 && out[i-1] != ' ' {
				b.WriteRune(' ')
			}
			b.WriteRune(r)
			if i < len(out)-1 && out[i+1] != ' ' {
				b.WriteRune(' ')
			}
			continue
		}
		b.WriteRune(r)
		if r == ';' && i < len(out)-1 && out[i+1] != ' ' {
			b.WriteRune(' ')
		}
	}
	return b.String()
}
