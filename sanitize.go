package main

import (
	"net/url"
	"path"
	"regexp"
	"strings"
)

func set(words string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(words) {
		m[w] = true
	}
	return m
}

var (
	htmlElems = set(`html head title body section article aside nav header footer main div p span
		h1 h2 h3 h4 h5 h6 hgroup br hr a em strong b i u s strike small big sub sup code pre kbd samp
		var tt blockquote q cite abbr acronym dfn del ins mark time address ul ol li dl dt dd table
		thead tbody tfoot tr td th caption col colgroup img figure figcaption ruby rt rp rb rtc bdo
		bdi wbr center font details summary data meta link style`)
	// Elements removed together with everything inside them.
	htmlDropped = map[string]string{
		"script": "script", "iframe": "embedded frame or object", "frame": "embedded frame or object",
		"frameset": "embedded frame or object", "object": "embedded frame or object",
		"embed": "embedded frame or object", "applet": "embedded frame or object",
		"audio": "audio or video element", "video": "audio or video element",
		"input": "form control", "button": "form control", "select": "form control",
		"textarea": "form control", "datalist": "form control", "option": "form control",
		"optgroup": "form control", "output": "form control", "keygen": "form control",
		"base": "base URL override", "source": "", "track": "", "param": "", "canvas": "",
		"template": "", "noembed": "", "noframes": "", "map": "", "area": "", "dialog": "",
		"menu": "", "bgsound": "audio or video element",
	}
	htmlDropSev = map[string]int{
		"script": sevHigh, "embedded frame or object": sevMedium, "audio or video element": sevInfo,
		"form control": sevMedium, "base URL override": sevMedium,
	}
	htmlGlobalAttrs = set(`id class title lang dir role hidden align valign width height bgcolor
		color border clear nowrap hspace vspace`)
	htmlElemAttrs = map[string]map[string]bool{
		"a":          set("name"),
		"img":        set("alt"),
		"td":         set("colspan rowspan headers scope abbr"),
		"th":         set("colspan rowspan headers scope abbr"),
		"table":      set("cellpadding cellspacing summary frame rules"),
		"col":        set("span"),
		"colgroup":   set("span"),
		"ol":         set("start type reversed"),
		"ul":         set("type"),
		"li":         set("value type"),
		"time":       set("datetime"),
		"font":       set("face size"),
		"data":       set("value"),
		"details":    set("open"),
		"bdo":        set("dir"),
		"meta":       set("name content"),
		"blockquote": set(""),
	}

	svgElems = set(`svg g defs symbol use path rect circle ellipse line polyline polygon text tspan
		textPath title desc linearGradient radialGradient stop clipPath mask pattern image marker
		switch a style filter feBlend feColorMatrix feComponentTransfer feFuncR feFuncG feFuncB
		feFuncA feComposite feConvolveMatrix feDiffuseLighting feDisplacementMap feDistantLight
		feDropShadow feFlood feGaussianBlur feMerge feMergeNode feMorphology feOffset fePointLight
		feSpecularLighting feSpotLight feTile feTurbulence`)
	svgDropped = map[string]string{
		"script": "script", "foreignObject": "embedded frame or object", "animate": "", "set": "",
		"animateTransform": "", "animateMotion": "", "animateColor": "", "mpath": "", "feImage": "",
		"metadata": "", "cursor": "", "font": "", "font-face": "", "glyph": "", "missing-glyph": "",
		"audio": "audio or video element", "video": "audio or video element", "iframe": "embedded frame or object",
		"handler": "script", "listener": "script",
	}
	svgAttrs = set(`id class x y x1 y1 x2 y2 cx cy r rx ry width height d points transform viewBox
		preserveAspectRatio fill fill-opacity fill-rule stroke stroke-width stroke-linecap
		stroke-linejoin stroke-miterlimit stroke-dasharray stroke-dashoffset stroke-opacity opacity
		font-family font-size font-style font-weight font-variant font-stretch text-anchor
		text-decoration letter-spacing word-spacing dominant-baseline alignment-baseline
		baseline-shift dx dy rotate textLength lengthAdjust offset stop-color stop-opacity
		gradientUnits gradientTransform spreadMethod fx fy fr clip-path clip-rule clipPathUnits mask
		maskUnits maskContentUnits patternUnits patternContentUnits patternTransform marker-start
		marker-mid marker-end markerWidth markerHeight markerUnits refX refY orient display
		visibility overflow color version filter filterUnits primitiveUnits in in2 result
		stdDeviation mode type values k1 k2 k3 k4 operator scale xChannelSelector yChannelSelector
		flood-color flood-opacity numOctaves baseFrequency seed stitchTiles surfaceScale
		specularConstant specularExponent diffuseConstant kernelMatrix order divisor bias targetX
		targetY edgeMode kernelUnitLength preserveAlpha radius azimuth elevation z pointsAtX
		pointsAtY pointsAtZ limitingConeAngle tableValues slope intercept amplitude exponent
		shape-rendering text-rendering image-rendering color-interpolation
		color-interpolation-filters paint-order vector-effect mix-blend-mode isolation role
		startOffset method spacing side pathLength writing-mode direction unicode-bidi
		enable-background lang title`)
	svgRefAttrs = set(`fill stroke clip-path mask filter marker-start marker-mid marker-end`)

	mathElems = set(`math mrow mi mn mo mtext mspace ms mfrac msqrt mroot mstyle merror mpadded
		mphantom mfenced menclose msub msup msubsup munder mover munderover mmultiscripts
		mprescripts none mtable mtr mlabeledtr mtd maligngroup malignmark semantics annotation`)
	mathAttrs = set(`id class display displaystyle mathvariant mathsize mathcolor mathbackground
		dir fence separator stretchy symmetric maxsize minsize largeop movablelimits accent
		accentunder lspace rspace linethickness numalign denomalign bevelled notation open close
		separators columnalign rowalign columnspan rowspan columnspacing rowspacing columnlines
		rowlines frame framespacing width height depth voffset subscriptshift superscriptshift
		scriptlevel form encoding alttext xref`)

	attrNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.\-]*$`)
	schemeRe   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.\-]*:`)
)

// linkTarget describes what a URL in a book points at.
type linkTarget struct {
	kind string // "internal", "fragment", "web", "bad", "remote"
	path string // archive path for internal targets
	frag string
	host string
	raw  string
}

func stripCtl(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
}

// classifyURL decides what a reference found in the document at base means.
// Browsers ignore tabs and newlines inside URLs, so they are removed first.
func classifyURL(base, raw string) linkTarget {
	s := strings.TrimSpace(stripCtl(raw))
	t := linkTarget{raw: s}
	if s == "" {
		t.kind = "bad"
		return t
	}
	if strings.HasPrefix(s, "#") {
		t.kind, t.frag = "fragment", s[1:]
		return t
	}
	low := strings.ToLower(s)
	if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") {
		u, err := url.Parse(s)
		if err != nil || u.Host == "" || u.User != nil {
			t.kind = "bad"
			return t
		}
		t.kind, t.host = "web", strings.ToLower(u.Hostname())
		return t
	}
	if schemeRe.MatchString(s) || strings.HasPrefix(s, "/") || strings.ContainsRune(s, '\\') {
		t.kind = "bad"
		if strings.HasPrefix(s, "//") || strings.HasPrefix(s, "\\\\") {
			t.kind = "remote"
		}
		return t
	}
	p := s
	if i := strings.IndexByte(p, '#'); i >= 0 {
		p, t.frag = p[:i], p[i+1:]
	}
	if i := strings.IndexByte(p, '?'); i >= 0 {
		p = p[:i]
	}
	dec, err := url.PathUnescape(p)
	if err != nil {
		dec = p
	}
	if f, err := url.PathUnescape(t.frag); err == nil {
		t.frag = f
	}
	full := path.Clean(path.Join(path.Dir(base), dec))
	if dec == "" || full == "." || full == ".." || strings.HasPrefix(full, "../") || strings.HasPrefix(full, "/") {
		t.kind = "bad"
		return t
	}
	t.kind, t.path = "internal", full
	return t
}

// relURL writes the reference from one archive path to another.
func relURL(from, to, frag string) string {
	fd := strings.Split(path.Dir(from), "/")
	if path.Dir(from) == "." {
		fd = nil
	}
	tp := strings.Split(to, "/")
	i := 0
	for i < len(fd) && i < len(tp)-1 && fd[i] == tp[i] {
		i++
	}
	var parts []string
	for j := i; j < len(fd); j++ {
		parts = append(parts, "..")
	}
	for _, seg := range tp[i:] {
		parts = append(parts, url.PathEscape(seg))
	}
	out := strings.Join(parts, "/")
	if frag != "" {
		out += "#" + (&url.URL{Fragment: frag}).EscapedFragment()
	}
	return out
}

// san rewrites one document.
type san struct {
	bk       *book
	docPath  string
	hasSVG   bool
	hasMath  bool
	inHead   bool
	styleCtx *cssCtx
}

func (s *san) count(key string, sev int, snippet ...string) {
	s.bk.count(key, sev, append([]string{s.docPath}, snippet...)...)
}

// href applies the link policy to a clickable link. ok is false when the
// link must become plain text.
func (s *san) href(raw string) (string, bool) {
	t := classifyURL(s.docPath, raw)
	switch t.kind {
	case "fragment":
		return "#" + (&url.URL{Fragment: t.frag}).EscapedFragment(), true
	case "internal":
		if k := s.bk.kept[t.path]; k == "doc" || k == "image" || k == "svg" {
			return relURL(s.docPath, t.path, t.frag), true
		}
		s.bk.note("links to missing or removed files unlinked", s.docPath, t.path)
		return "", false
	case "web":
		if s.bk.opt.NoWebLinks {
			s.count("web links turned into plain text", sevInfo)
			return "", false
		}
		s.bk.webLink(t.host)
		return t.raw, true
	case "remote":
		s.count("link to a network share or scheme-less host", sevHigh, t.raw)
		return "", false
	}
	low := strings.ToLower(t.raw)
	switch {
	case strings.HasPrefix(low, "javascript:") || strings.HasPrefix(low, "vbscript:") || strings.HasPrefix(low, "data:"):
		s.count("script or data link", sevHigh, t.raw)
	case strings.HasPrefix(low, "file:"):
		s.count("link to a local file", sevHigh, t.raw)
	case strings.HasPrefix(low, "mailto:") || strings.HasPrefix(low, "tel:"):
		s.count("mail or phone link turned into plain text", sevInfo, t.raw)
	case schemeRe.MatchString(low):
		s.count("link with an app-specific scheme", sevHigh, t.raw)
	default:
		s.bk.note("malformed links unlinked")
	}
	return "", false
}

// resource resolves a reference that loads automatically (image, style).
func (s *san) resource(raw, want string) (string, bool) {
	return s.bk.resolveResource(s.docPath, raw, want)
}

func (s *san) style(n *Node, out *[]Attr) {
	if v, ok := n.attr("", "style"); ok {
		if c := sanitizeStyleAttr(v, s.styleCtx); c != "" {
			*out = append(*out, Attr{"", "style", c})
		}
	}
}

func (s *san) common(n *Node, allowed map[string]bool, extra map[string]bool) []Attr {
	var out []Attr
	for _, a := range n.Attrs {
		low := strings.ToLower(a.Name)
		switch {
		case a.NS == "" && strings.HasPrefix(low, "on") && len(low) > 2:
			s.count("event handler", sevHigh, a.Name+"="+a.Val)
		case a.NS == "" && (allowed[a.Name] || extra[a.Name]):
			out = append(out, Attr{"", a.Name, stripCtl(a.Val)})
		case a.NS == "" && strings.HasPrefix(low, "aria-") && attrNameRe.MatchString(a.Name):
			out = append(out, Attr{"", a.Name, stripCtl(a.Val)})
		case a.NS == nsXML && (a.Name == "lang" || a.Name == "space"):
			out = append(out, Attr{nsXML, a.Name, stripCtl(a.Val)})
		case a.NS == nsEPUB && a.Name == "type":
			out = append(out, Attr{nsEPUB, "type", stripCtl(a.Val)})
		}
	}
	s.style(n, &out)
	return out
}

// subtreeDropped reports whether an element is removed with its content.
// The text comparison used for verification relies on the same rule.
func subtreeDropped(n *Node) (reason string, dropped bool) {
	switch n.NS {
	case nsXHTML, "":
		r, ok := htmlDropped[strings.ToLower(n.Name)]
		return r, ok
	case nsSVG:
		r, ok := svgDropped[n.Name]
		return r, ok
	case nsMath:
		if n.Name == "annotation-xml" {
			return "", true
		}
	case nsEPUB:
		if n.Name == "case" || n.Name == "trigger" {
			return "", true
		}
	}
	return "", false
}

func (s *san) kids(n *Node, depth int) []*Node {
	var out []*Node
	for _, k := range n.Kids {
		s.node(k, &out, depth+1)
	}
	return out
}

func (s *san) node(n *Node, out *[]*Node, depth int) {
	if n.isText() {
		*out = append(*out, &Node{Text: n.Text})
		return
	}
	if depth > maxXMLDepth {
		return
	}
	if reason, drop := subtreeDropped(n); drop {
		if reason != "" {
			s.count(reason, htmlDropSev[reason], "<"+n.Name+"> "+n.get("src")+" "+strings.Join(strings.Fields(n.textContent()), " "))
		}
		return
	}
	switch n.NS {
	case nsSVG:
		s.svg(n, out, depth)
		return
	case nsMath:
		s.math(n, out, depth)
		return
	case nsXHTML, "":
	default:
		*out = append(*out, s.kids(n, depth)...) // foreign wrapper: keep its text only
		return
	}
	name := strings.ToLower(n.Name)
	if name == "form" {
		s.count("form", sevMedium)
	}
	if !htmlElems[name] {
		*out = append(*out, s.kids(n, depth)...)
		return
	}
	e := &Node{NS: nsXHTML, Name: name}
	switch name {
	case "meta":
		if he, ok := n.attr("", "http-equiv"); ok {
			if strings.EqualFold(strings.TrimSpace(he), "refresh") {
				s.count("automatic page redirect", sevHigh)
			}
			return
		}
		nm := n.get("name")
		if nm == "" || !s.inHead {
			return
		}
		e.Attrs = []Attr{{"", "name", stripCtl(nm)}, {"", "content", stripCtl(n.get("content"))}}
		*out = append(*out, e)
		return
	case "link":
		rel := strings.ToLower(n.get("rel"))
		if !strings.Contains(rel, "stylesheet") || strings.Contains(rel, "alternate") {
			return
		}
		u, ok := s.resource(n.get("href"), "css")
		if !ok {
			return
		}
		e.Attrs = []Attr{{"", "rel", "stylesheet"}, {"", "type", "text/css"}, {"", "href", u}}
		*out = append(*out, e)
		return
	case "style":
		css := sanitizeCSS(n.textContent(), s.styleCtx)
		if strings.TrimSpace(css) == "" {
			return
		}
		e.Attrs = []Attr{{"", "type", "text/css"}}
		e.Kids = []*Node{{Text: "\n" + css}}
		*out = append(*out, e)
		return
	case "img":
		u, ok := s.resource(n.get("src"), "image")
		if !ok {
			return
		}
		e.Attrs = append([]Attr{{"", "src", u}}, s.common(n, htmlGlobalAttrs, htmlElemAttrs["img"])...)
		if _, has := e.attr("", "alt"); !has {
			e.Attrs = append(e.Attrs, Attr{"", "alt", ""})
		}
		*out = append(*out, e)
		return
	case "a":
		e.Attrs = s.common(n, htmlGlobalAttrs, htmlElemAttrs["a"])
		if h, ok := n.attr("", "href"); ok {
			if u, keep := s.href(h); keep {
				e.Attrs = append(e.Attrs, Attr{"", "href", u})
			}
		}
	case "head":
		e.Attrs = nil
		s.inHead = true
		e.Kids = s.kids(n, depth)
		s.inHead = false
		*out = append(*out, e)
		return
	default:
		e.Attrs = s.common(n, htmlGlobalAttrs, htmlElemAttrs[name])
	}
	e.Kids = s.kids(n, depth)
	*out = append(*out, e)
}

func (s *san) svg(n *Node, out *[]*Node, depth int) {
	if !svgElems[n.Name] {
		*out = append(*out, s.kids(n, depth)...)
		return
	}
	s.hasSVG = true
	e := &Node{NS: nsSVG, Name: n.Name}
	if n.Name == "style" {
		css := sanitizeCSS(n.textContent(), s.styleCtx)
		if strings.TrimSpace(css) == "" {
			return
		}
		e.Kids = []*Node{{Text: css}}
		*out = append(*out, e)
		return
	}
	href, hasHref := "", false
	for _, a := range n.Attrs {
		low := strings.ToLower(a.Name)
		switch {
		case a.Name == "href" && (a.NS == "" || a.NS == nsXLink):
			href, hasHref = a.Val, true
		case a.NS == "" && strings.HasPrefix(low, "on") && len(low) > 2:
			s.count("event handler", sevHigh)
		case a.NS == nsXML && (a.Name == "lang" || a.Name == "space"):
			e.Attrs = append(e.Attrs, Attr{nsXML, a.Name, stripCtl(a.Val)})
		case a.NS == "" && (svgAttrs[a.Name] || strings.HasPrefix(low, "aria-") && attrNameRe.MatchString(a.Name)):
			v := stripCtl(a.Val)
			if strings.Contains(strings.ToLower(v), "url(") {
				// Only references to something inside this drawing.
				if !svgRefAttrs[a.Name] || !localURLRef.MatchString(strings.TrimSpace(v)) {
					continue
				}
			}
			e.Attrs = append(e.Attrs, Attr{"", a.Name, v})
		}
	}
	s.style(n, &e.Attrs)
	if hasHref {
		switch n.Name {
		case "image":
			u, ok := s.resource(href, "image")
			if !ok {
				return
			}
			e.Attrs = append(e.Attrs, Attr{nsXLink, "href", u})
		case "a":
			if u, ok := s.href(href); ok {
				e.Attrs = append(e.Attrs, Attr{nsXLink, "href", u})
			}
		default:
			if h := strings.TrimSpace(stripCtl(href)); strings.HasPrefix(h, "#") {
				e.Attrs = append(e.Attrs, Attr{nsXLink, "href", h})
			} else if n.Name == "use" {
				return
			}
		}
	} else if n.Name == "image" {
		return
	}
	e.Kids = s.kids(n, depth)
	*out = append(*out, e)
}

var localURLRef = regexp.MustCompile(`^url\(\s*['"]?#[A-Za-z0-9_.:\-]+['"]?\s*\)(\s+[A-Za-z0-9#(),.% ]*)?$`)

func (s *san) math(n *Node, out *[]*Node, depth int) {
	if !mathElems[n.Name] {
		*out = append(*out, s.kids(n, depth)...)
		return
	}
	s.hasMath = true
	e := &Node{NS: nsMath, Name: n.Name}
	for _, a := range n.Attrs {
		if a.NS == "" && mathAttrs[a.Name] {
			e.Attrs = append(e.Attrs, Attr{"", a.Name, stripCtl(a.Val)})
		}
	}
	e.Kids = s.kids(n, depth)
	*out = append(*out, e)
}

// visibleText returns the readable text of a chapter: everything in the
// body outside elements that are removed with their content.
func visibleText(root *Node) string {
	var b strings.Builder
	var rec func(n *Node, depth int)
	rec = func(n *Node, depth int) {
		if n.isText() {
			b.WriteString(n.Text)
			return
		}
		if depth > maxXMLDepth {
			return
		}
		if _, drop := subtreeDropped(n); drop {
			return
		}
		name := strings.ToLower(n.Name)
		if (n.NS == nsXHTML || n.NS == "") && (name == "head" || name == "style") || n.NS == nsSVG && n.Name == "style" {
			return
		}
		for _, k := range n.Kids {
			rec(k, depth+1)
		}
	}
	rec(root, 0)
	return strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if (r < 0x20 && r != '\n' && r != '\t' && r != '\r') || r == 0xfffe || r == 0xffff {
			return -1
		}
		return r
	}, b.String())), " ")
}
