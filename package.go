package main

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
)

type manItem struct {
	ID, Href, Path, MediaType, Props, Fallback string
}

type spineRef struct{ IDRef, Linear, Props string }

type dcEntry struct {
	Name, Val string
	Attrs     []Attr
}

type metaEntry struct {
	Name, Content                        string // EPUB 2
	Property, Refines, Scheme, ID, Value string // EPUB 3
}

type guideRef struct{ Type, Title, Href string }

type pkg struct {
	Path     string
	V3       bool
	UniqueID string
	Title    string
	Dir      string
	DC       []dcEntry
	Metas    []metaEntry
	Items    []manItem
	byID     map[string]*manItem
	Spine    []spineRef
	TocID    string
	PPD      string
	Guide    []guideRef
}

func (p *pkg) doctype() string {
	if p.V3 {
		return "<!DOCTYPE html>\n"
	}
	return `<!DOCTYPE html PUBLIC "-//W3C//DTD XHTML 1.1//EN" "http://www.w3.org/TR/xhtml11/DTD/xhtml11.dtd">` + "\n"
}

var (
	dcNames = set(`title creator subject description publisher contributor date type format
		identifier source language relation coverage rights`)
	idRe         = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.\-]*$`)
	metaNameOK   = set(`cover calibre:series calibre:series_index calibre:title_sort`)
	metaPropOK   = regexp.MustCompile(`^(dcterms:[A-Za-z]+|belongs-to-collection|collection-type|group-position|title-type|display-seq|file-as|role|alternate-script|identifier-type|source-of|meta-auth|rendition:(layout|orientation|spread|flow|align-x-center)|schema:[A-Za-z]+|a11y:[A-Za-z]+|ibooks:specified-fonts|ibooks:version)$`)
	itemPropOK   = set(`nav cover-image`)
	spinePropOK  = set(`page-spread-left page-spread-right rendition:page-spread-center rendition:layout-pre-paginated rendition:layout-reflowable rendition:spread-none rendition:spread-auto rendition:spread-both rendition:spread-landscape rendition:flow-auto rendition:flow-paginated rendition:flow-scrolled-doc rendition:flow-scrolled-continuous`)
	guideTypeRe  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9.\-]*$`)
	relatorRe    = regexp.MustCompile(`^[A-Za-z0-9:.\-]{1,32}$`)
	dateEventRe  = regexp.MustCompile(`^[A-Za-z\-]{1,32}$`)
	langRe       = regexp.MustCompile(`^[A-Za-z0-9\-]{1,35}$`)
	maxMetaValue = 64 << 10
)

func parsePackage(path string, data []byte) (*pkg, error) {
	root, err := parseXML(data)
	if err != nil {
		return nil, err
	}
	if root.Name != "package" {
		return nil, errors.New("root element is not <package>")
	}
	p := &pkg{Path: path, byID: map[string]*manItem{}}
	p.V3 = strings.HasPrefix(strings.TrimSpace(root.get("version")), "3")
	p.UniqueID = root.get("unique-identifier")
	if d := root.get("dir"); d == "ltr" || d == "rtl" {
		p.Dir = d
	}
	clean := func(s string) string {
		s = strings.TrimSpace(stripCtl(s))
		if len(s) > maxMetaValue {
			s = s[:maxMetaValue]
		}
		return strings.ToValidUTF8(s, "")
	}
	if md := root.child("metadata"); md != nil {
		md.walk(func(n *Node) {
			name := strings.ToLower(n.Name)
			switch {
			case n.NS == nsDC && dcNames[name]:
				e := dcEntry{Name: name, Val: clean(n.textContent())}
				for _, a := range n.Attrs {
					v := clean(a.Val)
					switch {
					case a.NS == "" && a.Name == "id" && idRe.MatchString(v):
						e.Attrs = append(e.Attrs, Attr{"", "id", v})
					case a.NS == nsXML && a.Name == "lang" && langRe.MatchString(v):
						e.Attrs = append(e.Attrs, Attr{nsXML, "lang", v})
					case p.V3:
						// opf:* attributes are EPUB 2 only.
					case (a.NS == nsOPF || a.NS == "") && a.Name == "role" && relatorRe.MatchString(v):
						e.Attrs = append(e.Attrs, Attr{nsOPF, "role", v})
					case (a.NS == nsOPF || a.NS == "") && a.Name == "scheme" && relatorRe.MatchString(v):
						e.Attrs = append(e.Attrs, Attr{nsOPF, "scheme", v})
					case (a.NS == nsOPF || a.NS == "") && a.Name == "event" && dateEventRe.MatchString(v):
						e.Attrs = append(e.Attrs, Attr{nsOPF, "event", v})
					case (a.NS == nsOPF || a.NS == "") && a.Name == "file-as":
						e.Attrs = append(e.Attrs, Attr{nsOPF, "file-as", v})
					}
				}
				if e.Val != "" {
					if name == "title" && p.Title == "" {
						p.Title = e.Val
					}
					p.DC = append(p.DC, e)
				}
			case name == "meta":
				if prop := clean(n.get("property")); prop != "" {
					if !p.V3 || !metaPropOK.MatchString(prop) {
						return
					}
					m := metaEntry{Property: prop, Value: clean(n.textContent())}
					if r := clean(n.get("refines")); strings.HasPrefix(r, "#") && idRe.MatchString(r[1:]) {
						m.Refines = r
					}
					if s := clean(n.get("scheme")); relatorRe.MatchString(s) {
						m.Scheme = s
					}
					if id := clean(n.get("id")); idRe.MatchString(id) {
						m.ID = id
					}
					p.Metas = append(p.Metas, m)
				} else if nm := clean(n.get("name")); metaNameOK[nm] {
					p.Metas = append(p.Metas, metaEntry{Name: nm, Content: clean(n.get("content"))})
				}
			}
		})
	}
	if man := root.child("manifest"); man != nil {
		for _, it := range man.children("item") {
			m := manItem{ID: it.get("id"), Href: it.get("href"), MediaType: it.get("media-type"),
				Props: it.get("properties"), Fallback: it.get("fallback")}
			if t := classifyURL(path, m.Href); t.kind == "internal" {
				m.Path = t.path
			}
			p.Items = append(p.Items, m)
		}
	}
	if len(p.Items) > maxEntries {
		return nil, errors.New("too many manifest items")
	}
	for i := range p.Items {
		if _, dup := p.byID[p.Items[i].ID]; !dup {
			p.byID[p.Items[i].ID] = &p.Items[i]
		}
	}
	if sp := root.child("spine"); sp != nil {
		p.TocID = sp.get("toc")
		if d := sp.get("page-progression-direction"); d == "ltr" || d == "rtl" {
			p.PPD = d
		}
		for _, r := range sp.children("itemref") {
			p.Spine = append(p.Spine, spineRef{r.get("idref"), r.get("linear"), r.get("properties")})
		}
	}
	if g := root.child("guide"); g != nil {
		for _, r := range g.children("reference") {
			p.Guide = append(p.Guide, guideRef{clean(r.get("type")), clean(r.get("title")), r.get("href")})
		}
	}
	return p, nil
}

func writeAttrs(b *strings.Builder, attrs []Attr) {
	for _, a := range attrs {
		b.WriteByte(' ')
		if a.NS != "" {
			b.WriteString(nsPrefix[a.NS] + ":")
		}
		b.WriteString(a.Name + `="` + xmlAttr(a.Val) + `"`)
	}
}

// writePackage generates the package file for the rebuilt book.
func writePackage(b *book) []byte {
	p := b.pkg
	var w strings.Builder
	version := "2.0"
	if p.V3 {
		version = "3.0"
	}

	// Output ids: reuse the original where it is a valid, unused name.
	paths := make([]string, 0, len(b.out))
	for path := range b.out {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	outID := map[string]string{}
	used := map[string]bool{}
	firstItem := map[string]*manItem{}
	for i := range p.Items {
		it := &p.Items[i]
		if _, ok := b.out[it.Path]; ok && firstItem[it.Path] == nil {
			firstItem[it.Path] = it
			if idRe.MatchString(it.ID) && !used[it.ID] {
				outID[it.Path] = it.ID
				used[it.ID] = true
			}
		}
	}
	n := 0
	for _, path := range paths {
		for outID[path] == "" {
			n++
			if id := fmt.Sprintf("item-%d", n); !used[id] {
				outID[path], used[id] = id, true
			}
		}
	}
	idFor := func(origID string) string {
		if it := p.byID[origID]; it != nil {
			return outID[it.Path]
		}
		return ""
	}

	// Unique identifier.
	uid := ""
	for _, e := range p.DC {
		if e.Name != "identifier" {
			continue
		}
		for _, a := range e.Attrs {
			if a.NS == "" && a.Name == "id" && a.Val == p.UniqueID {
				uid = a.Val
			}
		}
	}
	dc := p.DC
	if uid == "" {
		uid = "pub-id"
		for i := range dc {
			if dc[i].Name == "identifier" {
				hasID := false
				for _, a := range dc[i].Attrs {
					hasID = hasID || (a.NS == "" && a.Name == "id")
				}
				if !hasID {
					e := dc[i]
					e.Attrs = append([]Attr{{"", "id", uid}}, e.Attrs...)
					dc = append(append(append([]dcEntry{}, dc[:i]...), e), dc[i+1:]...)
					uid = "pub-id!"
					break
				}
			}
		}
		if uid == "pub-id!" {
			uid = "pub-id"
		} else {
			sum := sha256.Sum256(b.files[p.Path])
			h := hex.EncodeToString(sum[:16])
			dc = append(dc, dcEntry{Name: "identifier", Attrs: []Attr{{"", "id", uid}},
				Val: "urn:uuid:" + h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]})
		}
	}
	hasTitle, hasLang := false, false
	for _, e := range dc {
		hasTitle = hasTitle || e.Name == "title"
		hasLang = hasLang || e.Name == "language"
	}
	if !hasTitle {
		dc = append(dc, dcEntry{Name: "title", Val: "Untitled"})
	}
	if !hasLang {
		dc = append(dc, dcEntry{Name: "language", Val: "und"})
	}

	w.WriteString(xmlDecl)
	w.WriteString(`<package xmlns="` + nsOPF + `" version="` + version + `" unique-identifier="` + xmlAttr(uid) + `"`)
	if p.Dir != "" {
		w.WriteString(` dir="` + p.Dir + `"`)
	}
	for _, m := range p.Metas {
		if strings.HasPrefix(m.Property, "ibooks:") {
			w.WriteString(` prefix="ibooks: http://vocabulary.itunes.apple.com/rdf/ibooks/vocabulary-extensions-1.0/"`)
			break
		}
	}
	w.WriteString(">\n  <metadata xmlns:dc=\"" + nsDC + "\" xmlns:opf=\"" + nsOPF + "\">\n")
	for _, e := range dc {
		w.WriteString("    <dc:" + e.Name)
		writeAttrs(&w, e.Attrs)
		w.WriteString(">" + xmlText(e.Val) + "</dc:" + e.Name + ">\n")
	}
	for _, m := range p.Metas {
		switch {
		case m.Property != "":
			w.WriteString(`    <meta property="` + xmlAttr(m.Property) + `"`)
			if m.Refines != "" {
				w.WriteString(` refines="` + xmlAttr(m.Refines) + `"`)
			}
			if m.Scheme != "" {
				w.WriteString(` scheme="` + xmlAttr(m.Scheme) + `"`)
			}
			if m.ID != "" {
				w.WriteString(` id="` + xmlAttr(m.ID) + `"`)
			}
			w.WriteString(">" + xmlText(m.Value) + "</meta>\n")
		case m.Name == "cover":
			if id := idFor(m.Content); id != "" {
				w.WriteString(`    <meta name="cover" content="` + xmlAttr(id) + `"/>` + "\n")
			}
		default:
			w.WriteString(`    <meta name="` + xmlAttr(m.Name) + `" content="` + xmlAttr(m.Content) + `"/>` + "\n")
		}
	}
	w.WriteString("  </metadata>\n  <manifest>\n")
	for _, path := range paths {
		w.WriteString(`    <item id="` + xmlAttr(outID[path]) + `" href="` + xmlAttr(relURL(p.Path, path, "")) +
			`" media-type="` + b.otype[path] + `"`)
		if it := firstItem[path]; it != nil && p.V3 {
			var props []string
			for _, pr := range strings.Fields(it.Props) {
				if itemPropOK[pr] {
					props = append(props, pr)
				}
			}
			if b.hasSVG[path] {
				props = append(props, "svg")
			}
			if b.hasMML[path] {
				props = append(props, "mathml")
			}
			if len(props) > 0 {
				w.WriteString(` properties="` + strings.Join(props, " ") + `"`)
			}
		}
		if it := firstItem[path]; it != nil && it.Fallback != "" {
			if fb := idFor(it.Fallback); fb != "" && fb != outID[path] {
				w.WriteString(` fallback="` + xmlAttr(fb) + `"`)
			}
		}
		w.WriteString("/>\n")
	}
	w.WriteString("  </manifest>\n  <spine")
	if toc := p.byID[p.TocID]; toc != nil && b.kept[toc.Path] == "ncx" {
		w.WriteString(` toc="` + xmlAttr(outID[toc.Path]) + `"`)
	} else if !p.V3 {
		// EPUB 2 readers look for the table of contents through this attribute.
		for _, path := range paths {
			if b.kept[path] == "ncx" {
				w.WriteString(` toc="` + xmlAttr(outID[path]) + `"`)
				break
			}
		}
	}
	if p.PPD != "" && p.V3 {
		w.WriteString(` page-progression-direction="` + p.PPD + `"`)
	}
	w.WriteString(">\n")
	for _, s := range p.Spine {
		id := idFor(s.IDRef)
		if id == "" {
			continue
		}
		w.WriteString(`    <itemref idref="` + xmlAttr(id) + `"`)
		if s.Linear == "no" {
			w.WriteString(` linear="no"`)
		}
		if p.V3 {
			var props []string
			for _, pr := range strings.Fields(s.Props) {
				if spinePropOK[pr] {
					props = append(props, pr)
				}
			}
			if len(props) > 0 {
				w.WriteString(` properties="` + strings.Join(props, " ") + `"`)
			}
		}
		w.WriteString("/>\n")
	}
	w.WriteString("  </spine>\n")
	var guide []string
	for _, g := range p.Guide {
		t := classifyURL(p.Path, g.Href)
		if t.kind != "internal" || b.kept[t.path] != "doc" || !guideTypeRe.MatchString(g.Type) {
			continue
		}
		line := `    <reference type="` + xmlAttr(g.Type) + `"`
		if g.Title != "" {
			line += ` title="` + xmlAttr(g.Title) + `"`
		}
		guide = append(guide, line+` href="`+xmlAttr(relURL(p.Path, t.path, t.frag))+`"/>`+"\n")
	}
	if len(guide) > 0 {
		w.WriteString("  <guide>\n" + strings.Join(guide, "") + "  </guide>\n")
	}
	w.WriteString("</package>\n")
	return []byte(w.String())
}

var (
	ncxElems = set(`ncx head meta docTitle docAuthor text navMap navPoint navLabel content pageList
		pageTarget navList navTarget navInfo`)
	ncxAttrs    = set(`id playOrder class type value version`)
	ncxMetaName = set(`dtb:uid dtb:depth dtb:totalPageCount dtb:maxPageNumber`)
)

// rebuildNCX writes a fresh table of contents from the whitelisted parts of
// the original one.
func rebuildNCX(b *book, path string) ([]byte, error) {
	root, err := parseXML(b.files[path])
	if err != nil {
		return nil, err
	}
	if root.Name != "ncx" {
		return nil, errors.New("not a table of contents")
	}
	var conv func(n *Node, depth int) *Node
	conv = func(n *Node, depth int) *Node {
		if n.isText() {
			return &Node{Text: n.Text}
		}
		if !ncxElems[n.Name] || depth > 200 {
			return nil
		}
		e := &Node{NS: nsNCX, Name: n.Name}
		switch n.Name {
		case "meta":
			if !ncxMetaName[n.get("name")] {
				return nil
			}
			e.Attrs = []Attr{{"", "name", n.get("name")}, {"", "content", stripCtl(n.get("content"))}}
			return e
		case "content":
			t := classifyURL(path, n.get("src"))
			if t.kind != "internal" || b.kept[t.path] != "doc" {
				return nil
			}
			e.Attrs = []Attr{{"", "src", relURL(path, t.path, t.frag)}}
			return e
		}
		for _, a := range n.Attrs {
			switch {
			case a.NS == "" && ncxAttrs[a.Name]:
				e.Attrs = append(e.Attrs, Attr{"", a.Name, stripCtl(a.Val)})
			case a.NS == nsXML && a.Name == "lang":
				e.Attrs = append(e.Attrs, Attr{nsXML, "lang", stripCtl(a.Val)})
			}
		}
		for _, k := range n.Kids {
			if k.isText() && n.Name != "text" {
				continue
			}
			if c := conv(k, depth+1); c != nil {
				e.Kids = append(e.Kids, c)
			}
		}
		// An entry without a usable target cannot be followed.
		if (n.Name == "navPoint" || n.Name == "pageTarget" || n.Name == "navTarget") && e.child("content") == nil {
			b.note("table of contents entries pointing at removed files dropped")
			return nil
		}
		return e
	}
	out := conv(root, 0)
	if out == nil || out.child("navMap") == nil {
		return nil, errors.New("table of contents is empty")
	}
	return serialize(out, xmlDecl, nil), nil
}

// readEncryption reads META-INF/encryption.xml. Font obfuscation is
// reversible without a secret and is undone; any other encryption means the
// content cannot be inspected, which is reported in drm.
func readEncryption(data []byte, p *pkg) (keys map[string][]byte, drm string) {
	if data == nil {
		return nil, ""
	}
	const msg = "the book has encrypted content (DRM) and cannot be inspected"
	root, err := parseXML(data)
	if err != nil {
		return nil, msg
	}
	keys = map[string][]byte{}
	bad := false
	root.walk(func(n *Node) {
		if n.Name != "EncryptedData" {
			return
		}
		alg, uri := "", ""
		n.walk(func(k *Node) {
			switch k.Name {
			case "EncryptionMethod":
				alg = k.get("Algorithm")
			case "CipherReference":
				uri = k.get("URI")
			}
		})
		target, err := url.PathUnescape(uri)
		if err != nil {
			target = uri
		}
		switch alg {
		case "http://www.idpf.org/2008/embedding":
			id := ""
			for _, e := range p.DC {
				for _, a := range e.Attrs {
					if e.Name == "identifier" && a.NS == "" && a.Name == "id" && a.Val == p.UniqueID {
						id = e.Val
					}
				}
			}
			id = strings.Map(func(r rune) rune {
				if r == ' ' || r == '\t' || r == '\r' || r == '\n' {
					return -1
				}
				return r
			}, id)
			sum := sha1.Sum([]byte(id))
			keys[target] = sum[:]
		case "http://ns.adobe.com/pdf/enc#RC":
			for _, e := range p.DC {
				if e.Name != "identifier" {
					continue
				}
				h := strings.ReplaceAll(strings.TrimPrefix(strings.ToLower(e.Val), "urn:uuid:"), "-", "")
				if k, err := hex.DecodeString(h); err == nil && len(k) == 16 {
					keys[target] = k
				}
			}
		default:
			bad = true
		}
	})
	if bad {
		return nil, msg
	}
	return keys, ""
}

func deobfuscate(d, key []byte) []byte {
	n := 1024
	if len(key) == 20 {
		n = 1040
	}
	if n > len(d) {
		n = len(d)
	}
	out := append([]byte(nil), d...)
	for i := 0; i < n; i++ {
		out[i] ^= key[i%len(key)]
	}
	return out
}

var appleOptions = map[string]map[string]bool{
	"specified-fonts":  set("true false"),
	"fixed-layout":     set("true false"),
	"open-to-spread":   set("true false"),
	"orientation-lock": set("landscape-only portrait-only none"),
}

// rebuildAppleOptions writes a known-good copy of the Apple Books display
// options, keeping only recognised settings.
func rebuildAppleOptions(data []byte) []byte {
	if data == nil {
		return nil
	}
	root, err := parseXML(data)
	if err != nil {
		return nil
	}
	var opts []string
	seen := map[string]bool{}
	root.walk(func(n *Node) {
		name, val := n.get("name"), strings.TrimSpace(n.textContent())
		if n.Name == "option" && appleOptions[name][val] && !seen[name] {
			seen[name] = true
			opts = append(opts, `    <option name="`+name+`">`+val+"</option>\n")
		}
	})
	if len(opts) == 0 {
		return nil
	}
	return []byte(xmlDecl + "<display_options>\n  <platform name=\"*\">\n" + strings.Join(opts, "") + "  </platform>\n</display_options>\n")
}
