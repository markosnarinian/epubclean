package main

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"
)

const (
	sevInfo = iota
	sevLow
	sevMedium
	sevHigh
)

var sevNames = [...]string{"info", "low", "medium", "high"}

// Options are the per-book policy switches.
type Options struct {
	NoWebLinks bool
	DropFonts  bool
}

// Event records something done to one file of a book.
type Event struct {
	Verb string // dropped, fixed, blocked
	Path string
	Msg  string
	Sev  int
}

// Counter records how often something was removed from a book's markup.
type Counter struct {
	Key     string
	Sev     int
	N       int
	Samples []string // where it was found, for the detailed view
}

const (
	verdictCleaned     = "cleaned"
	verdictUntouched   = "left untouched"
	verdictQuarantined = "quarantined"
)

// Result is the outcome of rebuilding one book in memory.
type Result struct {
	Verdict string
	Reasons []string
	Events  []Event
	Counts  []Counter
	Notes   []string
	// NoteSamples lists, per note, a few of the places it applies to.
	NoteSamples map[string][]string
	Web         map[string]int
	Output      []byte
	Title       string
}

// HasFindings reports whether anything was removed, dropped or relabelled.
func (r *Result) HasFindings() bool { return len(r.Events) > 0 || len(r.Counts) > 0 }

// MaxSev is the highest severity among the findings.
func (r *Result) MaxSev() int {
	m := sevInfo
	for _, e := range r.Events {
		if e.Sev > m {
			m = e.Sev
		}
	}
	for _, c := range r.Counts {
		if c.Sev > m {
			m = c.Sev
		}
	}
	return m
}

type book struct {
	opt    Options
	files  map[string][]byte
	names  []string
	pkg    *pkg
	kept   map[string]string // archive path -> doc, css, image, svg, font, ncx
	out    map[string][]byte
	otype  map[string]string // media type written to the package file
	res    *Result
	counts map[string]*Counter
	notes  map[string][]string
	hasSVG map[string]bool
	hasMML map[string]bool
}

func (b *book) count(key string, sev int, sample ...string) {
	c := b.counts[key]
	if c == nil {
		c = &Counter{Key: key, Sev: sev}
		b.counts[key] = c
	}
	c.N++
	if len(sample) > 0 && len(c.Samples) < 5 {
		c.Samples = append(c.Samples, clip(strings.Join(sample, ": ")))
	}
}

func (b *book) note(s string, sample ...string) {
	cur := b.notes[s]
	if len(sample) > 0 && len(cur) < 8 {
		cur = append(cur, clip(strings.Join(sample, " -> ")))
	}
	b.notes[s] = cur
}

func (b *book) webLink(host string) { b.res.Web[host]++ }

func (b *book) event(verb, path, msg string, sev int) {
	b.res.Events = append(b.res.Events, Event{verb, path, msg, sev})
}

// resolveResource handles references that load without a click.
func (b *book) resolveResource(base, raw, want string) (string, bool) {
	t := classifyURL(base, raw)
	switch t.kind {
	case "internal":
		k := b.kept[t.path]
		if k == want || (want == "image" && k == "svg") {
			return relURL(base, t.path, t.frag), true
		}
		b.note("references to missing or removed files dropped", base, t.path)
	case "web":
		b.count(fmt.Sprintf("remote %s from %s", want, clip(t.host)), sevMedium, base, t.raw)
	case "remote":
		b.count("remote "+want+" from a network share or scheme-less host", sevHigh, base, t.raw)
	default:
		low := strings.ToLower(t.raw)
		switch {
		case strings.HasPrefix(low, "data:"):
			b.count("inline data "+want, sevLow, base)
		case strings.HasPrefix(low, "file:"):
			b.count("reference to a local file", sevHigh, base, t.raw)
		case schemeRe.MatchString(low):
			b.count("reference with an unexpected scheme", sevHigh, base, t.raw)
		}
	}
	return "", false
}

func (b *book) cssCtx(base string) *cssCtx {
	return &cssCtx{
		resolve: func(raw, kind string) (string, bool) { return b.resolveResource(base, raw, kind) },
		count:   func(key string, sev int) { b.count(key, sev, base) },
	}
}

// guarded runs f and converts a crash in a parser into an error.
func guarded(f func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("parser failure")
		}
	}()
	return f()
}

// Rebuild writes a new book from the whitelisted parts of data.
func Rebuild(data []byte, opt Options) *Result {
	res := &Result{Web: map[string]int{}}
	b := &book{opt: opt, files: map[string][]byte{}, kept: map[string]string{}, out: map[string][]byte{},
		otype: map[string]string{}, res: res, counts: map[string]*Counter{}, notes: map[string][]string{},
		hasSVG: map[string]bool{}, hasMML: map[string]bool{}}
	quarantine := func(reasons ...string) *Result {
		res.Verdict, res.Reasons = verdictQuarantined, reasons
		return res
	}
	untouched := func(reasons ...string) *Result {
		res.Verdict, res.Reasons = verdictUntouched, reasons
		res.Output = nil
		return res
	}

	if trimmed := trimZeroPadding(data); len(trimmed) != len(data) {
		data = trimmed
		b.note("zero padding after the end of the archive removed")
	}
	entries, problems, isZip := checkZip(data)
	if !isZip {
		return quarantine("not a ZIP archive")
	}
	if len(problems) > 0 {
		return quarantine(problems...)
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(zr.File) != len(entries) {
		return quarantine("the archive's two file listings disagree")
	}
	var total int64
	for i, f := range zr.File {
		if f.Name != entries[i].Name {
			return quarantine("the archive's two file listings disagree")
		}
		if strings.HasSuffix(f.Name, "/") {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return quarantine("entry cannot be read: " + clip(f.Name))
		}
		content, err := io.ReadAll(io.LimitReader(rc, int64(entries[i].USize)+1))
		rc.Close()
		if err != nil || uint64(len(content)) != entries[i].USize {
			return quarantine("entry is damaged or lies about its size: " + clip(f.Name))
		}
		total += int64(len(content))
		if total > maxTotalSize {
			return quarantine("contents expand beyond the size limit")
		}
		b.files[f.Name] = content
		b.names = append(b.names, f.Name)
	}
	if mt, ok := b.files["mimetype"]; !ok || strings.TrimSpace(string(mt)) != "application/epub+zip" {
		b.note("missing or wrong mimetype entry replaced")
	}

	// Locate and read the package file.
	cont, ok := b.files["META-INF/container.xml"]
	if !ok {
		return untouched("no META-INF/container.xml, so this is not a readable EPUB")
	}
	opfPath := ""
	if root, err := parseXML(cont); err == nil {
		root.walk(func(n *Node) {
			if n.Name == "rootfile" && opfPath == "" {
				if t := classifyURL("x", n.get("full-path")); t.kind == "internal" {
					opfPath = t.path
				}
			}
		})
	}
	opfData, ok := b.files[opfPath]
	if opfPath == "" || !ok {
		return untouched("the package file named by the container is missing")
	}
	p, err := parsePackage(opfPath, opfData)
	if err != nil {
		return untouched("the package file cannot be read: " + err.Error())
	}
	b.pkg = p
	res.Title = clip(p.Title)

	// Encryption: font obfuscation is undone, anything else is DRM.
	obf, encErr := readEncryption(b.files["META-INF/encryption.xml"], p)
	if encErr != "" {
		return quarantine(encErr)
	}
	for path, key := range obf {
		if d, ok := b.files[path]; ok {
			b.files[path] = deobfuscate(d, key)
		}
	}
	// Classify every declared file by its content.
	listed := map[string]bool{opfPath: true}
	type cand struct {
		it   *manItem
		kind string
	}
	var cands []cand
	for i := range p.Items {
		it := &p.Items[i]
		if it.Path == "" || listed[it.Path] {
			continue
		}
		data, ok := b.files[it.Path]
		if !ok {
			continue
		}
		listed[it.Path] = true
		kind, msg, sev := classify(it.MediaType, data)
		if kind == "" {
			b.event("dropped", it.Path, msg, sev)
			continue
		}
		cands = append(cands, cand{it, kind})
	}
	for _, name := range b.names {
		if listed[name] || name == "mimetype" || strings.HasPrefix(name, "META-INF/") {
			continue
		}
		sev := sevMedium
		k := sniff(b.files[name])
		if dangerousKinds[k] {
			sev = sevHigh
		}
		desc := "not in the book's file list"
		if k != "" {
			desc = kindName(k) + ", " + desc
		}
		if isJunk(name) {
			b.event("dropped", name, "store or system leftover", sevInfo)
			continue
		}
		b.event("dropped", name, desc, sev)
	}
	for _, name := range b.names {
		if !strings.HasPrefix(name, "META-INF/") {
			continue
		}
		switch name {
		case "META-INF/container.xml", "META-INF/com.apple.ibooks.display-options.xml":
		case "META-INF/encryption.xml":
			b.note("font obfuscation removed")
		case "META-INF/signatures.xml", "META-INF/rights.xml":
			b.event("dropped", name, "signature or rights file", sevInfo)
		default:
			sev, desc := sevInfo, "store or app leftover"
			if k := sniff(b.files[name]); dangerousKinds[k] {
				sev, desc = sevHigh, kindName(k)+" hidden in the metadata folder"
			}
			b.event("dropped", name, desc, sev)
		}
	}

	// Raster images.
	for _, c := range cands {
		if c.kind != "image" {
			continue
		}
		var outData []byte
		var mt, fixed string
		err := guarded(func() (e error) {
			outData, mt, fixed, e = rebuildImage(b.files[c.it.Path], c.it.MediaType)
			return
		})
		if err != nil {
			b.event("dropped", c.it.Path, "image cannot be decoded: "+err.Error(), sevMedium)
			continue
		}
		if fixed != "" {
			b.event("fixed", c.it.Path, fixed, sevInfo)
		}
		b.kept[c.it.Path], b.out[c.it.Path], b.otype[c.it.Path] = "image", outData, mt
	}
	// Fonts.
	nFonts := 0
	for _, c := range cands {
		if c.kind != "font" {
			continue
		}
		if opt.DropFonts {
			b.event("dropped", c.it.Path, "font removed on request", sevInfo)
			continue
		}
		var outData []byte
		var warn string
		err := guarded(func() (e error) {
			outData, warn, e = rebuildFont(b.files[c.it.Path])
			return
		})
		if err != nil {
			b.event("dropped", c.it.Path, "font cannot be rebuilt: "+err.Error(), sevInfo)
			continue
		}
		if warn != "" {
			b.note(warn)
		}
		nFonts++
		b.kept[c.it.Path], b.out[c.it.Path], b.otype[c.it.Path] = "font", outData, "application/vnd.ms-opentype"
	}
	if nFonts > 0 {
		b.note(fmt.Sprintf("%d fonts rebuilt from their outlines", nFonts))
	}
	// Stylesheets: mark all as present first so @import can resolve.
	for _, c := range cands {
		if c.kind == "css" {
			b.kept[c.it.Path] = "css"
		}
	}
	// Documents are parsed before any is rewritten, so links between them
	// can be checked against what survives.
	type parsed struct {
		it   *manItem
		root *Node
		svg  bool
	}
	var docs []parsed
	for _, c := range cands {
		if c.kind != "doc" && c.kind != "svg" {
			continue
		}
		var root *Node
		lenient := false
		if bytes.Contains(b.files[c.it.Path], []byte("<!ENTITY")) {
			b.count("entity declaration", sevHigh, c.it.Path)
		}
		err := guarded(func() (e error) {
			root, e = parseXML(b.files[c.it.Path])
			if e != nil && c.kind == "doc" {
				root, e = parseHTML(b.files[c.it.Path])
				lenient = true
			}
			return
		})
		isSVG := err == nil && root.Name == "svg"
		isHTML := err == nil && strings.EqualFold(root.Name, "html") && (root.NS == nsXHTML || root.NS == "")
		switch {
		case err != nil || (!isSVG && !isHTML):
			what := "cannot be parsed"
			if err == nil {
				what = "is not an XHTML or SVG document (" + clip(root.Name) + ")"
			}
			b.event("dropped", c.it.Path, "document "+what, sevMedium)
			continue
		case isSVG:
			b.kept[c.it.Path] = "svg"
		default:
			b.kept[c.it.Path] = "doc"
		}
		if lenient {
			b.event("fixed", c.it.Path, "malformed markup repaired", sevInfo)
		}
		docs = append(docs, parsed{c.it, root, isSVG})
	}
	for _, c := range cands {
		if c.kind != "css" {
			continue
		}
		src, _ := toUTF8(b.files[c.it.Path])
		var css string
		if err := guarded(func() error { css = sanitizeCSS(string(src), b.cssCtx(c.it.Path)); return nil }); err != nil {
			delete(b.kept, c.it.Path)
			b.event("dropped", c.it.Path, "stylesheet cannot be parsed", sevMedium)
			continue
		}
		b.out[c.it.Path], b.otype[c.it.Path] = []byte(css), "text/css"
	}
	var mismatch []string
	for _, d := range docs {
		path := d.it.Path
		s := &san{bk: b, docPath: path, styleCtx: b.cssCtx(path)}
		var outDoc []byte
		err := guarded(func() error {
			var kids []*Node
			s.node(d.root, &kids, 0)
			var top *Node
			for _, k := range kids {
				if !k.isText() {
					top = k
					break
				}
			}
			if top == nil {
				return fmt.Errorf("nothing left after cleaning")
			}
			if d.svg {
				outDoc = serialize(top, xmlDecl, nil)
				return nil
			}
			outDoc = serialize(top, xmlDecl+p.doctype(), map[string]string{"epub": nsEPUB})
			return nil
		})
		if err != nil {
			delete(b.kept, path)
			b.event("dropped", path, "document cannot be rewritten: "+err.Error(), sevMedium)
			continue
		}
		// Verification: the readable text must survive unchanged.
		if !d.svg {
			back, err := parseXML(outDoc)
			if err != nil || visibleText(back) != visibleText(d.root) {
				mismatch = append(mismatch, path)
			}
		}
		b.hasSVG[path], b.hasMML[path] = s.hasSVG, s.hasMath
		b.out[path] = outDoc
		if d.svg {
			b.otype[path] = "image/svg+xml"
		} else {
			b.otype[path] = "application/xhtml+xml"
		}
	}
	// Table of contents (EPUB 2).
	for _, c := range cands {
		if c.kind != "ncx" {
			continue
		}
		var outDoc []byte
		err := guarded(func() (e error) { outDoc, e = rebuildNCX(b, c.it.Path); return })
		if err != nil {
			b.event("dropped", c.it.Path, "table of contents cannot be parsed", sevMedium)
			continue
		}
		b.kept[c.it.Path], b.out[c.it.Path], b.otype[c.it.Path] = "ncx", outDoc, "application/x-dtbncx+xml"
	}

	// Reading order must survive.
	var blocked []string
	spineKept := 0
	for _, sp := range p.Spine {
		it := p.byID[sp.IDRef]
		if it == nil {
			continue
		}
		_, present := b.files[it.Path]
		switch k := b.kept[it.Path]; {
		case k == "doc" || k == "svg" || k == "image":
			spineKept++
		case !present:
			// Nothing to lose: no reading app could show this entry either.
			b.event("fixed", it.Path, "listed in the reading order but missing from the book, entry removed", sevInfo)
		default:
			blocked = append(blocked, it.Path)
			b.event("blocked", it.Path, "part of the reading order cannot be kept", sevMedium)
		}
	}
	finish := func() {
		for _, c := range b.counts {
			res.Counts = append(res.Counts, *c)
		}
		sort.Slice(res.Counts, func(i, j int) bool {
			if res.Counts[i].Sev != res.Counts[j].Sev {
				return res.Counts[i].Sev > res.Counts[j].Sev
			}
			return res.Counts[i].Key < res.Counts[j].Key
		})
		res.NoteSamples = b.notes
		for n := range b.notes {
			res.Notes = append(res.Notes, n)
		}
		sort.Strings(res.Notes)
	}
	finish()
	if len(blocked) > 0 {
		return untouched(fmt.Sprintf("%d item(s) in the reading order cannot be cleaned", len(blocked)))
	}
	if spineKept == 0 {
		return untouched("the book has no readable chapters")
	}
	if len(mismatch) > 0 {
		for _, m := range mismatch {
			b.event("blocked", m, "text changed during cleaning", sevMedium)
		}
		return untouched(fmt.Sprintf("text of %d chapter(s) would change", len(mismatch)))
	}

	// Write the new archive.
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	stamp := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	put := func(name string, content []byte, method uint16) error {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: method, Modified: stamp})
		if err != nil {
			return err
		}
		_, err = w.Write(content)
		return err
	}
	werr := put("mimetype", []byte("application/epub+zip"), zip.Store)
	if werr == nil {
		werr = put("META-INF/container.xml", []byte(xmlDecl+`<container version="1.0" xmlns="`+nsCont+`">
  <rootfiles>
    <rootfile full-path="`+xmlAttr(opfPath)+`" media-type="application/oebps-package+xml"/>
  </rootfiles>
</container>
`), zip.Deflate)
	}
	if disp := rebuildAppleOptions(b.files["META-INF/com.apple.ibooks.display-options.xml"]); disp != nil && werr == nil {
		werr = put("META-INF/com.apple.ibooks.display-options.xml", disp, zip.Deflate)
	}
	if werr == nil {
		werr = put(opfPath, writePackage(b), zip.Deflate)
	}
	paths := make([]string, 0, len(b.out))
	for path := range b.out {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		if werr == nil {
			werr = put(path, b.out[path], zip.Deflate)
		}
	}
	if werr == nil {
		werr = zw.Close()
	}
	if werr != nil {
		return untouched("the rebuilt book could not be assembled: " + werr.Error())
	}
	res.Verdict = verdictCleaned
	res.Output = buf.Bytes()
	return res
}

// Clean rebuilds a book and then verifies the result by rebuilding the
// output again: a clean book must come through with nothing left to remove.
func Clean(data []byte, opt Options) *Result {
	res := Rebuild(data, opt)
	if res.Verdict != verdictCleaned {
		return res
	}
	again := Rebuild(res.Output, opt)
	if again.Verdict != verdictCleaned {
		res.Verdict, res.Output = verdictUntouched, nil
		res.Reasons = append([]string{"the rebuilt copy failed its own check"}, again.Reasons...)
		return res
	}
	if again.HasFindings() {
		res.Verdict, res.Output = verdictUntouched, nil
		res.Reasons = []string{"the rebuilt copy still contains removable content"}
		for _, e := range again.Events {
			res.Reasons = append(res.Reasons, e.Verb+" "+e.Path+": "+e.Msg)
		}
		for _, c := range again.Counts {
			res.Reasons = append(res.Reasons, c.Key)
		}
	}
	return res
}

const xmlDecl = "<?xml version=\"1.0\" encoding=\"utf-8\"?>\n"

func xmlAttr(s string) string {
	var b strings.Builder
	escText(&b, s, true)
	return b.String()
}

func xmlText(s string) string {
	var b strings.Builder
	escText(&b, s, false)
	return b.String()
}

func isJunk(name string) bool {
	base := name[strings.LastIndexByte(name, '/')+1:]
	switch strings.ToLower(base) {
	case ".ds_store", "thumbs.db", "itunesmetadata.plist", "itunesartwork", "desktop.ini", "calibre_bookmarks.txt":
		return true
	}
	return strings.HasPrefix(base, "._") || strings.HasPrefix(name, "__MACOSX/")
}

// classify decides how a declared file is handled, from its content first
// and its declared type second. kind is "" when the file is dropped.
func classify(declared string, data []byte) (kind, msg string, sev int) {
	dt := strings.ToLower(strings.TrimSpace(declared))
	if i := strings.IndexByte(dt, ';'); i >= 0 {
		dt = strings.TrimSpace(dt[:i])
	}
	isFontType := strings.HasPrefix(dt, "font/") || strings.Contains(dt, "font") || dt == "application/vnd.ms-opentype"
	k := sniff(data)
	switch {
	case dangerousKinds[k]:
		return "", kindName(k) + " declared as " + clip(dt), sevHigh
	case k == "jpeg" || k == "png" || k == "gif" || k == "webp" || k == "bmp" || k == "tiff":
		if strings.HasPrefix(dt, "image/") || dt == "application/octet-stream" || dt == "" {
			return "image", "", 0
		}
		return "", kindName(k) + " declared as " + clip(dt), sevMedium
	case k == "sfnt" || k == "woff":
		if isFontType || dt == "application/octet-stream" || dt == "" {
			return "font", "", 0
		}
		return "", kindName(k) + " declared as " + clip(dt), sevMedium
	case k == "woff2" || k == "ttc":
		return "", kindName(k) + " is not a supported font format", sevInfo
	case k == "audio" || k == "video":
		return "", "audio or video", sevInfo
	case k != "":
		return "", kindName(k) + " declared as " + clip(dt), sevMedium
	}
	switch {
	case dt == "application/xhtml+xml" || dt == "text/html":
		if looksLikeText(data) {
			return "doc", "", 0
		}
	case dt == "image/svg+xml":
		if looksLikeText(data) {
			return "svg", "", 0
		}
	case dt == "text/css":
		if looksLikeText(data) {
			return "css", "", 0
		}
	case dt == "application/x-dtbncx+xml":
		if looksLikeText(data) {
			return "ncx", "", 0
		}
	case strings.Contains(dt, "javascript") || strings.Contains(dt, "ecmascript"):
		return "", "script file", sevHigh
	case strings.HasPrefix(dt, "audio/") || strings.HasPrefix(dt, "video/") || dt == "application/smil+xml":
		return "", "audio, video or narration timing", sevInfo
	case dt == "application/vnd.adobe-page-template+xml" || dt == "application/pls+xml" ||
		dt == "application/vnd.epub.search-key-map+xml" || dt == "application/oebps-page-map+xml" ||
		dt == "application/vnd.adobe.page-map+xml" || dt == "text/plain":
		return "", "unsupported extra (" + clip(dt) + ")", sevInfo
	case dt == "application/x-dtbook+xml":
		return "", "DTBook chapter, cannot be cleaned", sevMedium
	case isFontType || dt == "application/vnd.ms-fontobject":
		return "", "unsupported or unreadable font", sevInfo
	}
	return "", "unrecognised content, " + sizeStr(len(data)) + " (declared as " + clip(dt) + ")", sevMedium
}

func sizeStr(n int) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%d KB", n>>10)
	}
	return fmt.Sprintf("%d bytes", n)
}
