package main

import (
	"strings"
)

// A small CSS tokenizer and rewriter. The output is assembled from tokens,
// so nothing reaches it that the tokenizer did not understand.

type cssTok struct {
	kind byte // w space, i ident, f function, a at-keyword, s string, u url, h hash, d delimiter/other, one of {}()[];:,
	val  string
}

func isNameChar(c byte) bool {
	return c == '-' || c == '_' || c >= 0x80 || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func cssTokenize(s string) []cssTok {
	var out []cssTok
	i := 0
	readName := func() string {
		j := i
		for j < len(s) && (isNameChar(s[j]) || (s[j] == '\\' && j+1 < len(s) && s[j+1] != '\n')) {
			if s[j] == '\\' {
				j++
			}
			j++
		}
		n := s[i:j]
		i = j
		return n
	}
	readString := func(q byte) (string, bool) {
		j := i + 1
		var b strings.Builder
		for j < len(s) {
			c := s[j]
			switch {
			case c == q:
				i = j + 1
				return b.String(), true
			case c == '\n':
				i = j
				return "", false
			case c == '\\' && j+1 < len(s):
				if s[j+1] == '\n' {
					j += 2
					continue
				}
				// Keep escapes verbatim; the value is re-quoted on output.
				b.WriteByte(c)
				b.WriteByte(s[j+1])
				j += 2
				continue
			}
			b.WriteByte(c)
			j++
		}
		i = j
		return "", false
	}
	for i < len(s) {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f':
			for i < len(s) && strings.IndexByte(" \t\n\r\f", s[i]) >= 0 {
				i++
			}
			out = append(out, cssTok{'w', " "})
		case c == '/' && i+1 < len(s) && s[i+1] == '*':
			end := strings.Index(s[i+2:], "*/")
			if end < 0 {
				i = len(s)
			} else {
				i += end + 4
			}
		case c == '<' && strings.HasPrefix(s[i:], "<!--"):
			i += 4
		case c == '-' && strings.HasPrefix(s[i:], "-->"):
			i += 3
		case c == '"' || c == '\'':
			v, ok := readString(c)
			if !ok {
				out = append(out, cssTok{'!', ""}) // bad string poisons its declaration
				continue
			}
			out = append(out, cssTok{'s', v})
		case c == '@':
			i++
			out = append(out, cssTok{'a', strings.ToLower(readName())})
		case c == '#':
			i++
			out = append(out, cssTok{'h', readName()})
		case isNameChar(c) && !(c >= '0' && c <= '9') || c == '\\':
			name := readName()
			if name == "" { // lone backslash
				i++
				out = append(out, cssTok{'!', ""})
				continue
			}
			if i < len(s) && s[i] == '(' {
				i++
				if strings.EqualFold(name, "url") {
					// url( ... ) with a quoted or bare argument.
					j := i
					for j < len(s) && strings.IndexByte(" \t\n\r\f", s[j]) >= 0 {
						j++
					}
					if j < len(s) && (s[j] == '"' || s[j] == '\'') {
						i = j
						v, ok := readString(s[j])
						for i < len(s) && strings.IndexByte(" \t\n\r\f", s[i]) >= 0 {
							i++
						}
						if !ok || i >= len(s) || s[i] != ')' {
							out = append(out, cssTok{'!', ""})
							continue
						}
						i++
						out = append(out, cssTok{'u', v})
						continue
					}
					end := strings.IndexByte(s[j:], ')')
					if end < 0 {
						i = len(s)
						out = append(out, cssTok{'!', ""})
						continue
					}
					v := strings.TrimSpace(s[j : j+end])
					i = j + end + 1
					if strings.ContainsAny(v, "\"'( \t\n") {
						out = append(out, cssTok{'!', ""})
						continue
					}
					out = append(out, cssTok{'u', v})
					continue
				}
				out = append(out, cssTok{'f', name})
				continue
			}
			out = append(out, cssTok{'i', name})
		case strings.IndexByte("{}()[];:,", c) >= 0:
			out = append(out, cssTok{c, string(c)})
			i++
		default:
			// Numbers, dimensions, percentages and single delimiters.
			j := i
			if (c >= '0' && c <= '9') || c == '.' || c == '+' {
				for j < len(s) && ((s[j] >= '0' && s[j] <= '9') || s[j] == '.' || s[j] == '+' || s[j] == '%' ||
					(s[j] >= 'a' && s[j] <= 'z') || (s[j] >= 'A' && s[j] <= 'Z') || (s[j] == '-' && j > i && (s[j-1] == 'e' || s[j-1] == 'E'))) {
					j++
				}
			}
			if j == i {
				j = i + 1
			}
			if c < 0x20 || c == 0x7f || c == '<' || c == '\\' {
				i = j
				continue
			}
			out = append(out, cssTok{'d', s[i:j]})
			i = j
		}
	}
	return out
}

var cssFuncs = map[string]bool{}

func init() {
	for _, f := range strings.Fields(`rgb rgba hsl hsla hwb lab lch oklab oklch color color-mix calc min max clamp
		var attr counter counters format local linear-gradient radial-gradient conic-gradient
		repeating-linear-gradient repeating-radial-gradient repeating-conic-gradient
		-webkit-linear-gradient -webkit-radial-gradient -moz-linear-gradient -moz-radial-gradient
		-webkit-gradient from to color-stop translate translatex translatey translatez translate3d
		scale scalex scaley scalez scale3d rotate rotatex rotatey rotatez rotate3d skew skewx skewy
		matrix matrix3d perspective cubic-bezier steps minmax repeat fit-content rect inset circle
		ellipse polygon drop-shadow blur brightness contrast grayscale hue-rotate invert opacity
		saturate sepia symbols env
		not is where has lang dir nth-child nth-last-child nth-of-type nth-last-of-type
		host host-context slotted matches -webkit-any -moz-any`) {
		cssFuncs[f] = true
	}
}

var cssBlockAt = map[string]string{
	"media": "rules", "supports": "rules", "layer": "rules", "-epub-media": "rules",
	"keyframes": "rules", "-webkit-keyframes": "rules", "-moz-keyframes": "rules",
	"font-face": "decls", "page": "decls", "counter-style": "decls",
}

type cssCtx struct {
	// resolve maps a URL found in a stylesheet to the URL to write instead.
	// kind is "font" inside @font-face src, "css" for @import, else "image".
	resolve func(raw, kind string) (string, bool)
	count   func(key string, sev int)
}

type cssParser struct {
	t   []cssTok
	p   int
	ctx *cssCtx
	out strings.Builder
}

func sanitizeCSS(src string, ctx *cssCtx) string {
	if len(src) > 8<<20 {
		src = src[:8<<20]
	}
	ps := &cssParser{t: cssTokenize(src), ctx: ctx}
	ps.rules(0)
	return ps.out.String()
}

// sanitizeStyleAttr rewrites the value of a style attribute.
func sanitizeStyleAttr(src string, ctx *cssCtx) string {
	ps := &cssParser{t: cssTokenize(src), ctx: ctx}
	decls := ps.declList(ps.t, "")
	return strings.Join(decls, "; ")
}

// until collects tokens up to (not including) a top-level stop token.
func (ps *cssParser) until(stops string) []cssTok {
	depth := 0
	start := ps.p
	for ps.p < len(ps.t) {
		k := ps.t[ps.p].kind
		if depth == 0 && strings.IndexByte(stops, k) >= 0 {
			break
		}
		switch k {
		case '(', '[', 'f':
			depth++
		case ')', ']':
			if depth > 0 {
				depth--
			}
		}
		ps.p++
	}
	return ps.t[start:ps.p]
}

// block returns the tokens inside a { } block, assuming p is at '{'.
func (ps *cssParser) block() []cssTok {
	ps.p++
	depth := 1
	start := ps.p
	for ps.p < len(ps.t) {
		switch ps.t[ps.p].kind {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				b := ps.t[start:ps.p]
				ps.p++
				return b
			}
		}
		ps.p++
	}
	return ps.t[start:ps.p]
}

func trimTok(t []cssTok) []cssTok {
	for len(t) > 0 && t[0].kind == 'w' {
		t = t[1:]
	}
	for len(t) > 0 && t[len(t)-1].kind == 'w' {
		t = t[:len(t)-1]
	}
	return t
}

func (ps *cssParser) rules(depth int) {
	if depth > 16 {
		return
	}
	for ps.p < len(ps.t) {
		k := ps.t[ps.p].kind
		if k == 'w' || k == ';' || k == '}' {
			ps.p++
			continue
		}
		prelude := trimTok(ps.until("{;"))
		if ps.p >= len(ps.t) {
			if len(prelude) > 0 && prelude[0].kind == 'a' {
				ps.atStatement(prelude)
			}
			return
		}
		if ps.t[ps.p].kind == ';' {
			ps.p++
			if len(prelude) > 0 && prelude[0].kind == 'a' {
				ps.atStatement(prelude)
			}
			continue
		}
		body := ps.block()
		if len(prelude) == 0 {
			continue
		}
		if prelude[0].kind == 'a' {
			name := prelude[0].val
			mode := cssBlockAt[name]
			head, ok := ps.plain(prelude[1:], false)
			if !ok || mode == "" {
				continue
			}
			at := "@" + name
			if head != "" {
				at += " " + head
			}
			if mode == "rules" {
				sub := &cssParser{t: body, ctx: ps.ctx}
				sub.rules(depth + 1)
				ps.out.WriteString(at + " {\n" + sub.out.String() + "}\n")
				continue
			}
			kind := ""
			if name == "font-face" {
				kind = "font"
			}
			decls := ps.declList(body, kind)
			if name == "font-face" {
				hasSrc := false
				for _, d := range decls {
					if strings.HasPrefix(d, "src:") {
						hasSrc = true
					}
				}
				if !hasSrc {
					continue
				}
			}
			ps.out.WriteString(at + " {\n")
			for _, d := range decls {
				ps.out.WriteString("  " + d + ";\n")
			}
			ps.out.WriteString("}\n")
			continue
		}
		sel, ok := ps.plain(prelude, true)
		if !ok || sel == "" {
			continue
		}
		decls := ps.declList(body, "")
		ps.out.WriteString(sel + " {\n")
		for _, d := range decls {
			ps.out.WriteString("  " + d + ";\n")
		}
		ps.out.WriteString("}\n")
	}
}

func (ps *cssParser) atStatement(prelude []cssTok) {
	rest := trimTok(prelude[1:])
	switch prelude[0].val {
	case "import":
		if len(rest) == 0 || (rest[0].kind != 's' && rest[0].kind != 'u') {
			return
		}
		u, ok := ps.ctx.resolve(cssUnescape(rest[0].val), "css")
		if !ok {
			return
		}
		tail, ok := ps.plain(rest[1:], false)
		if !ok {
			return
		}
		ps.out.WriteString(`@import "` + cssQuote(u) + `"`)
		if tail != "" {
			ps.out.WriteString(" " + tail)
		}
		ps.out.WriteString(";\n")
	case "namespace":
		// Namespace URLs are identifiers; they are never fetched.
		var parts []string
		for _, t := range rest {
			switch t.kind {
			case 'i':
				parts = append(parts, t.val)
			case 's', 'u':
				parts = append(parts, `"`+cssQuote(cssUnescape(t.val))+`"`)
			case 'w':
			default:
				return
			}
		}
		ps.out.WriteString("@namespace " + strings.Join(parts, " ") + ";\n")
	}
}

// plain writes tokens that may contain neither URLs nor blocks. Used for
// selectors and at-rule preludes.
func (ps *cssParser) plain(t []cssTok, selector bool) (string, bool) {
	var b strings.Builder
	for _, x := range trimTok(t) {
		switch x.kind {
		case 'u', 'a', '!', '{', '}', ';':
			return "", false
		case 'f':
			if !cssFuncs[strings.ToLower(x.val)] {
				return "", false
			}
			b.WriteString(x.val + "(")
		case 's':
			b.WriteString(`"` + cssQuote(x.val) + `"`)
		case 'h':
			b.WriteString("#" + x.val)
		default:
			b.WriteString(x.val)
		}
	}
	return b.String(), true
}

// declList rewrites the declarations of one block.
func (ps *cssParser) declList(t []cssTok, urlKind string) []string {
	var out []string
	sub := &cssParser{t: t, ctx: ps.ctx}
	for sub.p < len(sub.t) {
		k := sub.t[sub.p].kind
		if k == 'w' || k == ';' {
			sub.p++
			continue
		}
		item := trimTok(sub.until(";{"))
		if sub.p < len(sub.t) && sub.t[sub.p].kind == '{' {
			// Nested block (page margin boxes and the like).
			body := sub.block()
			if len(item) == 1 && item[0].kind == 'a' && strings.HasPrefix(item[0].val, "top-") ||
				len(item) == 1 && item[0].kind == 'a' && (strings.HasPrefix(item[0].val, "bottom-") ||
					strings.HasPrefix(item[0].val, "left-") || strings.HasPrefix(item[0].val, "right-")) {
				inner := ps.declList(body, "")
				out = append(out, "@"+item[0].val+" { "+strings.Join(inner, "; ")+" }")
			}
			continue
		}
		if d, ok := ps.decl(item, urlKind); ok {
			out = append(out, d)
		}
	}
	return out
}

func (ps *cssParser) decl(t []cssTok, urlKind string) (string, bool) {
	if len(t) < 3 || t[0].kind != 'i' {
		return "", false
	}
	i := 1
	for i < len(t) && t[i].kind == 'w' {
		i++
	}
	if i >= len(t) || t[i].kind != ':' {
		return "", false
	}
	prop := strings.ToLower(t[0].val)
	if strings.ContainsRune(prop, '\\') {
		return "", false
	}
	if prop == "behavior" || prop == "-moz-binding" || prop == "-ms-behavior" {
		ps.ctx.count("legacy script-like style", sevHigh)
		return "", false
	}
	val := trimTok(t[i+1:])
	if len(val) == 0 {
		return "", false
	}
	kind := "image"
	if urlKind == "font" && prop == "src" {
		kind = "font"
		// Keep only the sources that survive; drop the rest of the list.
		var kept []string
		for _, seg := range splitComma(val) {
			if s, ok := ps.value(seg, kind); ok {
				kept = append(kept, s)
			}
		}
		if len(kept) == 0 {
			return "", false
		}
		return "src: " + strings.Join(kept, ", "), true
	}
	s, ok := ps.value(val, kind)
	if !ok {
		return "", false
	}
	return prop + ": " + s, true
}

func splitComma(t []cssTok) [][]cssTok {
	var out [][]cssTok
	depth, start := 0, 0
	for i, x := range t {
		switch x.kind {
		case '(', '[', 'f':
			depth++
		case ')', ']':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				out = append(out, t[start:i])
				start = i + 1
			}
		}
	}
	return append(out, t[start:])
}

func (ps *cssParser) value(t []cssTok, kind string) (string, bool) {
	var b strings.Builder
	t = trimTok(t)
	for i := 0; i < len(t); i++ {
		x := t[i]
		switch x.kind {
		case '!', '{', '}', ';', 'a':
			return "", false
		case 'u':
			u, ok := ps.ctx.resolve(cssUnescape(x.val), kind)
			if !ok {
				return "", false
			}
			b.WriteString(`url("` + cssQuote(u) + `")`)
		case 'f':
			name := strings.ToLower(x.val)
			if !cssFuncs[name] {
				if name == "expression" {
					ps.ctx.count("legacy script-like style", sevHigh)
				}
				return "", false
			}
			if kind == "font" && name == "format" {
				// Rebuilt fonts are always TrueType: say so.
				depth := 1
				for i++; i < len(t) && depth > 0; i++ {
					if t[i].kind == ')' {
						depth--
					} else if t[i].kind == 'f' || t[i].kind == '(' {
						depth++
					}
				}
				i--
				b.WriteString(`format("truetype")`)
				continue
			}
			b.WriteString(x.val + "(")
		case 's':
			b.WriteString(`"` + cssQuote(x.val) + `"`)
		case 'h':
			b.WriteString("#" + x.val)
		case 'i':
			if strings.ContainsRune(x.val, '\\') {
				return "", false
			}
			b.WriteString(x.val)
		default:
			b.WriteString(x.val)
		}
	}
	return b.String(), true
}

// cssUnescape resolves backslash escapes in a URL or string value.
func cssUnescape(s string) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 >= len(s) {
			b.WriteByte(s[i])
			continue
		}
		j := i + 1
		v, n := 0, 0
		for j < len(s) && n < 6 && isHex(s[j]) {
			v = v*16 + hexVal(s[j])
			j++
			n++
		}
		if n == 0 {
			b.WriteByte(s[i+1])
			i++
			continue
		}
		if j < len(s) && s[j] == ' ' {
			j++
		}
		if v > 0 && v < 0x110000 {
			b.WriteRune(rune(v))
		}
		i = j - 1
	}
	return b.String()
}

func isHex(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func hexVal(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	}
	return int(c-'A') + 10
}

// cssQuote prepares a string token's value for output between double
// quotes. Escapes already present are kept; a bare double quote is escaped.
func cssQuote(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\' && i+1 < len(s):
			b.WriteByte(c)
			b.WriteByte(s[i+1])
			i++
		case c == '\\':
		case c == '"':
			b.WriteString(`\"`)
		case c == '\n' || c == '\r' || c < 0x20:
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}
