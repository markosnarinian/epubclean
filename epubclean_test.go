package main

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/sfnt"
)

// ---- helpers: build books in memory ----

type entry struct {
	name string
	data []byte
}

type manifestItem struct{ id, href, mediaType string }

type bookSpec struct {
	items   []manifestItem
	spine   []string
	files   map[string]string // path under OEBPS/ -> content
	extra   map[string]string // archive path -> content, not in the manifest
	version string
}

func chapter(body string) string {
	return `<?xml version="1.0" encoding="utf-8"?>
<html xmlns="http://www.w3.org/1999/xhtml"><head><title>Chapter</title>
<link rel="stylesheet" type="text/css" href="style.css"/></head>
<body>` + body + `</body></html>`
}

func pngBytes() []byte {
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(1, 1, color.RGBA{200, 10, 10, 255})
	var b bytes.Buffer
	png.Encode(&b, img)
	return b.Bytes()
}

func basicSpec(body string) *bookSpec {
	return &bookSpec{
		items: []manifestItem{
			{"ch1", "ch1.xhtml", "application/xhtml+xml"},
			{"css", "style.css", "text/css"},
			{"img", "pic.png", "image/png"},
			{"ncx", "toc.ncx", "application/x-dtbncx+xml"},
		},
		spine: []string{"ch1"},
		files: map[string]string{
			"ch1.xhtml": chapter(body),
			"style.css": "p { color: #333; margin: 0 }\n",
			"pic.png":   string(pngBytes()),
			"toc.ncx": `<?xml version="1.0"?><ncx xmlns="http://www.daisy.org/z3986/2005/ncx/" version="2005-1">
<head><meta name="dtb:uid" content="id-1"/></head><docTitle><text>T</text></docTitle>
<navMap><navPoint id="n1" playOrder="1"><navLabel><text>One</text></navLabel><content src="ch1.xhtml"/></navPoint></navMap></ncx>`,
		},
	}
}

func (s *bookSpec) entries() []entry {
	v := s.version
	if v == "" {
		v = "2.0"
	}
	var opf strings.Builder
	opf.WriteString(`<?xml version="1.0"?><package xmlns="http://www.idpf.org/2007/opf" version="` + v + `" unique-identifier="uid">
<metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>Test Book</dc:title><dc:language>en</dc:language>
<dc:identifier id="uid">id-1</dc:identifier></metadata><manifest>`)
	for _, it := range s.items {
		opf.WriteString(`<item id="` + it.id + `" href="` + it.href + `" media-type="` + it.mediaType + `"/>`)
	}
	opf.WriteString(`</manifest><spine toc="ncx">`)
	for _, id := range s.spine {
		opf.WriteString(`<itemref idref="` + id + `"/>`)
	}
	opf.WriteString(`</spine></package>`)
	es := []entry{
		{"mimetype", []byte("application/epub+zip")},
		{"META-INF/container.xml", []byte(`<?xml version="1.0"?><container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><rootfiles><rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles></container>`)},
		{"OEBPS/content.opf", []byte(opf.String())},
	}
	var names []string
	for n := range s.files {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		es = append(es, entry{"OEBPS/" + n, []byte(s.files[n])})
	}
	names = names[:0]
	for n := range s.extra {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		es = append(es, entry{n, []byte(s.extra[n])})
	}
	return es
}

func zipOf(t *testing.T, es []entry) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	for _, e := range es {
		method := zip.Deflate
		if e.name == "mimetype" {
			method = zip.Store
		}
		w, err := zw.CreateHeader(&zip.FileHeader{Name: e.name, Method: method})
		if err != nil {
			t.Fatal(err)
		}
		w.Write(e.data)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func (s *bookSpec) build(t *testing.T) []byte { return zipOf(t, s.entries()) }

func unzip(t *testing.T, data []byte) map[string]string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, f := range zr.File {
		rc, _ := f.Open()
		b, _ := io.ReadAll(rc)
		rc.Close()
		out[f.Name] = string(b)
	}
	return out
}

func hasCount(r *Result, key string) bool {
	for _, c := range r.Counts {
		if strings.Contains(c.Key, key) {
			return true
		}
	}
	return false
}

func hasEvent(r *Result, verb, path, msg string) bool {
	for _, e := range r.Events {
		if e.Verb == verb && e.Path == path && strings.Contains(e.Msg, msg) {
			return true
		}
	}
	return false
}

func mustClean(t *testing.T, data []byte, opt Options) (*Result, map[string]string) {
	t.Helper()
	r := Clean(data, opt)
	if r.Verdict != verdictCleaned {
		t.Fatalf("verdict %q, reasons %v, events %v", r.Verdict, r.Reasons, r.Events)
	}
	// A cleaned book must come through a second time with nothing to remove.
	again := Clean(r.Output, opt)
	if again.Verdict != verdictCleaned || again.HasFindings() {
		t.Fatalf("second pass: %q %v %v", again.Verdict, again.Events, again.Counts)
	}
	return r, unzip(t, r.Output)
}

// ---- ordinary books ----

func TestOrdinaryBookKeepsItsText(t *testing.T) {
	body := `<h1 id="top">Title &amp; more</h1><p class="x">Hello <em>world</em>, caf&#233; <a href="#top">up</a> <img src="pic.png" alt="p"/></p>`
	r, files := mustClean(t, basicSpec(body).build(t), Options{})
	if r.HasFindings() {
		t.Fatalf("unexpected findings: %v %v", r.Events, r.Counts)
	}
	ch := files["OEBPS/ch1.xhtml"]
	for _, want := range []string{"Title &amp; more", "<em>world</em>", "café", `href="#top"`, `src="pic.png"`, `class="x"`, `href="style.css"`} {
		if !strings.Contains(ch, want) {
			t.Errorf("chapter lost %q:\n%s", want, ch)
		}
	}
	if files["mimetype"] != "application/epub+zip" {
		t.Error("mimetype entry wrong")
	}
	zr, _ := zip.NewReader(bytes.NewReader(r.Output), int64(len(r.Output)))
	if zr.File[0].Name != "mimetype" || zr.File[0].Method != zip.Store {
		t.Error("mimetype must be first and stored")
	}
	if !strings.Contains(files["OEBPS/toc.ncx"], `src="ch1.xhtml"`) {
		t.Error("table of contents lost its entry")
	}
	if !strings.Contains(files["OEBPS/content.opf"], `<itemref idref="ch1"/>`) {
		t.Error("spine lost its entry")
	}
}

func TestMalformedHTMLIsRepaired(t *testing.T) {
	s := basicSpec("")
	s.files["ch1.xhtml"] = `<html><head><title>x</title></head><body><p>one<br>two &nbsp; <b>three</p></body></html>`
	r, files := mustClean(t, s.build(t), Options{})
	if !hasEvent(r, "fixed", "OEBPS/ch1.xhtml", "repaired") {
		t.Errorf("expected a repair note, got %v", r.Events)
	}
	if !strings.Contains(files["OEBPS/ch1.xhtml"], "<br/>") {
		t.Errorf("not rewritten as XHTML: %s", files["OEBPS/ch1.xhtml"])
	}
}

// ---- hostile content inside a readable book ----

func TestActiveContentIsRemoved(t *testing.T) {
	body := `<p onclick="steal()">text <script>alert(1)</script>
<a href="javascript:alert(2)">js</a> <a href="file:///etc/passwd">f</a> <a href="\\host\share\x">unc</a>
<a href="mailto:a@example.com">mail</a> <a href="https://example.com/x">web</a>
<img src="http://tracker.example/pixel.gif" alt=""/><iframe src="https://evil.example/"></iframe>
<form action="https://evil.example/post"><input name="q"/></form>
<object data="x.swf"></object><video src="v.mp4"></video>
<span style="background:url(http://tracker.example/bg.png); color: red; width: expression(alert(1))">styled</span></p>
<svg xmlns="http://www.w3.org/2000/svg" onload="x()"><script>y()</script><circle r="4"/><foreignObject><p xmlns="http://www.w3.org/1999/xhtml">in</p></foreignObject></svg>`
	r, files := mustClean(t, basicSpec(body).build(t), Options{})
	ch := files["OEBPS/ch1.xhtml"]
	for _, bad := range []string{"script", "onclick", "onload", "javascript:", "file:", "host", "mailto:", "tracker.example", "iframe", "evil.example", "<form", "<input", "<object", "<video", "expression", "foreignObject"} {
		if strings.Contains(ch, bad) {
			t.Errorf("output still contains %q:\n%s", bad, ch)
		}
	}
	for _, keep := range []string{`href="https://example.com/x"`, "color: red", "<circle", ">js</a>", ">mail</a>", "styled"} {
		if !strings.Contains(ch, keep) {
			t.Errorf("output lost %q:\n%s", keep, ch)
		}
	}
	for _, key := range []string{"script", "event handler", "script or data link", "local file", "network share", "mail or phone", "remote image", "embedded frame", "form"} {
		if !hasCount(r, key) {
			t.Errorf("no finding for %q in %v", key, r.Counts)
		}
	}
	if r.MaxSev() != sevHigh {
		t.Error("expected a high-severity finding")
	}
	if r.Web["example.com"] != 1 {
		t.Errorf("web link domains: %v", r.Web)
	}
}

func TestNoWebLinks(t *testing.T) {
	body := `<p><a href="https://example.com/x">site</a> <a href="#a" id="a">in</a></p>`
	_, files := mustClean(t, basicSpec(body).build(t), Options{NoWebLinks: true})
	ch := files["OEBPS/ch1.xhtml"]
	if strings.Contains(ch, "example.com") || !strings.Contains(ch, ">site</a>") || !strings.Contains(ch, `href="#a"`) {
		t.Errorf("link policy not applied:\n%s", ch)
	}
}

func TestExternalEntityIsNotResolved(t *testing.T) {
	s := basicSpec("")
	s.files["ch1.xhtml"] = `<?xml version="1.0"?><!DOCTYPE html [<!ENTITY xxe SYSTEM "file:///etc/passwd">]>
<html xmlns="http://www.w3.org/1999/xhtml"><head><title>x</title></head><body><p>before &xxe; after</p></body></html>`
	r, files := mustClean(t, s.build(t), Options{})
	ch := files["OEBPS/ch1.xhtml"]
	if strings.Contains(ch, "ENTITY") || strings.Contains(ch, "root:") || strings.Contains(ch, "passwd") {
		t.Errorf("entity survived:\n%s", ch)
	}
	if !hasCount(r, "entity declaration") {
		t.Errorf("no finding: %v", r.Counts)
	}
}

func TestStylesheetIsRewritten(t *testing.T) {
	s := basicSpec("<p>x</p>")
	s.files["style.css"] = `@import url("http://evil.example/a.css");
@import "missing.css";
p { color: red; background: url(http://evil.example/t.png); behavior: url(x.htc) }
div { background-image: url("pic.png"); width: expression(1) ; margin: 1px }
a { -moz-binding: url(x.xml#y) }
@font-face { font-family: X; src: url(https://evil.example/f.woff) }
@media screen { h1 { font-size: 2em } }
</style><script>bad()</script>
`
	r, files := mustClean(t, s.build(t), Options{})
	css := files["OEBPS/style.css"]
	for _, bad := range []string{"evil.example", "@import", "behavior", "expression", "binding", "font-face", "script", "<"} {
		if strings.Contains(css, bad) {
			t.Errorf("stylesheet still contains %q:\n%s", bad, css)
		}
	}
	for _, keep := range []string{"color: red", `url("pic.png")`, "margin: 1px", "@media screen", "font-size: 2em"} {
		if !strings.Contains(css, keep) {
			t.Errorf("stylesheet lost %q:\n%s", keep, css)
		}
	}
	if !hasCount(r, "remote css") || !hasCount(r, "remote image") || !hasCount(r, "remote font") {
		t.Errorf("findings: %v", r.Counts)
	}
}

func TestDisguisedAndUnlistedFilesAreDropped(t *testing.T) {
	s := basicSpec(`<p>x <img src="cover.dat" alt=""/></p>`)
	s.items = append(s.items,
		manifestItem{"exe", "cover.dat", "image/jpeg"},
		manifestItem{"js", "app.js", "application/javascript"},
		manifestItem{"bogus", "myfile.bogusextension", "application/x-whatever"},
		manifestItem{"pdf", "extra.pdf", "application/pdf"},
		manifestItem{"snd", "a.mp3", "audio/mpeg"},
		manifestItem{"wrong", "fig.jpg", "image/jpeg"})
	s.files["cover.dat"] = "MZ\x90\x00\x03\x00\x00\x00 this is a program"
	s.files["app.js"] = "alert(1)"
	s.files["myfile.bogusextension"] = "\x01\x02\x03 who knows"
	s.files["extra.pdf"] = "%PDF-1.7 ..."
	s.files["a.mp3"] = "ID3\x03 sound"
	s.files["fig.jpg"] = string(pngBytes())
	s.extra = map[string]string{"OEBPS/hidden.bin": "\x7fELF....", "META-INF/calibre_bookmarks.txt": "x", "iTunesMetadata.plist": "<plist/>"}
	r, files := mustClean(t, s.build(t), Options{})
	checks := []struct{ path, msg string }{
		{"OEBPS/cover.dat", "Windows executable declared as image/jpeg"},
		{"OEBPS/app.js", "script file"},
		{"OEBPS/myfile.bogusextension", "unrecognised content"},
		{"OEBPS/extra.pdf", "PDF document"},
		{"OEBPS/a.mp3", "audio"},
		{"OEBPS/hidden.bin", "not in the book's file list"},
		{"META-INF/calibre_bookmarks.txt", "leftover"},
		{"iTunesMetadata.plist", "leftover"},
	}
	for _, c := range checks {
		if !hasEvent(r, "dropped", c.path, c.msg) {
			t.Errorf("no dropped event for %s (%s) in %v", c.path, c.msg, r.Events)
		}
		if _, ok := files[c.path]; ok {
			t.Errorf("%s survived", c.path)
		}
	}
	if !hasEvent(r, "fixed", "OEBPS/fig.jpg", "PNG declared as jpeg, kept and relabelled") {
		t.Errorf("no relabel event: %v", r.Events)
	}
	if !strings.Contains(files["OEBPS/content.opf"], `href="fig.jpg" media-type="image/png"`) {
		t.Errorf("not relabelled in the package file:\n%s", files["OEBPS/content.opf"])
	}
	if strings.Contains(files["OEBPS/ch1.xhtml"], "cover.dat") {
		t.Error("reference to a dropped file survived")
	}
	if strings.Contains(files["OEBPS/content.opf"], "cover.dat") {
		t.Error("manifest still lists a dropped file")
	}
}

func TestImageMetadataIsDropped(t *testing.T) {
	// A PNG with a text chunk and bytes appended after the image.
	p := pngBytes()
	iend := bytes.LastIndex(p, []byte("IEND")) - 4
	chunk := []byte("tEXtSECRET\x00data")
	text := binary.BigEndian.AppendUint32(nil, uint32(len(chunk)-4))
	text = binary.BigEndian.AppendUint32(append(text, chunk...), crc32.ChecksumIEEE(chunk))
	withMeta := append(append(append([]byte{}, p[:iend]...), text...), p[iend:]...)
	withMeta = append(withMeta, []byte("TRAILING-PAYLOAD")...)
	s := basicSpec(`<p><img src="pic.png" alt=""/></p>`)
	s.files["pic.png"] = string(withMeta)
	_, files := mustClean(t, s.build(t), Options{})
	out := files["OEBPS/pic.png"]
	if strings.Contains(out, "SECRET") || strings.Contains(out, "TRAILING-PAYLOAD") {
		t.Error("metadata or trailing data survived re-encoding")
	}
	if _, err := png.Decode(strings.NewReader(out)); err != nil {
		t.Errorf("output is not a PNG: %v", err)
	}
}

func TestUncleanableChapterLeavesBookUntouched(t *testing.T) {
	s := basicSpec("<p>x</p>")
	s.items = append(s.items, manifestItem{"dt", "part2.xml", "application/x-dtbook+xml"})
	s.spine = append(s.spine, "dt")
	s.files["part2.xml"] = `<?xml version="1.0"?><dtbook><book><p>text</p></book></dtbook>`
	r := Clean(s.build(t), Options{})
	if r.Verdict != verdictUntouched || r.Output != nil {
		t.Fatalf("verdict %q", r.Verdict)
	}
	if !hasEvent(r, "blocked", "OEBPS/part2.xml", "reading order") {
		t.Errorf("events: %v", r.Events)
	}
}

func TestMissingSpineFileAndZeroPadding(t *testing.T) {
	s := basicSpec("<p>x</p>")
	s.items = append(s.items, manifestItem{"gone", "gone.xhtml", "application/xhtml+xml"})
	s.spine = append(s.spine, "gone")
	padded := append(s.build(t), 0, 0, 0)
	r, files := mustClean(t, padded, Options{})
	if !hasEvent(r, "fixed", "OEBPS/gone.xhtml", "missing from the book") {
		t.Errorf("events: %v", r.Events)
	}
	if strings.Contains(files["OEBPS/content.opf"], "gone") {
		t.Error("package file still lists the missing chapter")
	}
	if len(r.Notes) == 0 || !strings.Contains(strings.Join(r.Notes, ";"), "zero padding") {
		t.Errorf("notes: %v", r.Notes)
	}
	// Padding that is not all zeros is still hidden data.
	quarantined(t, append(s.build(t), 0, 1, 0), "after the end")
}

// ---- tampered archives ----

func quarantined(t *testing.T, data []byte, want string) {
	t.Helper()
	r := Clean(data, Options{})
	if r.Verdict != verdictQuarantined {
		t.Fatalf("verdict %q (%v), want quarantined for %q", r.Verdict, r.Reasons, want)
	}
	if !strings.Contains(strings.Join(r.Reasons, "; "), want) {
		t.Errorf("reasons %v do not mention %q", r.Reasons, want)
	}
	if r.Output != nil {
		t.Error("a quarantined book must not be rebuilt")
	}
}

func TestArchiveTampering(t *testing.T) {
	base := basicSpec("<p>x</p>")
	good := base.build(t)

	t.Run("path traversal", func(t *testing.T) {
		quarantined(t, zipOf(t, append(base.entries(), entry{"../../evil.sh", []byte("x")})), "climbs out")
	})
	t.Run("absolute path", func(t *testing.T) {
		quarantined(t, zipOf(t, append(base.entries(), entry{"/etc/cron.d/x", []byte("x")})), "absolute")
	})
	t.Run("duplicate names", func(t *testing.T) {
		quarantined(t, zipOf(t, append(base.entries(), entry{"OEBPS/ch1.xhtml", []byte("other")})), "duplicate")
	})
	t.Run("data after the archive", func(t *testing.T) {
		quarantined(t, append(append([]byte{}, good...), []byte("MZ appended program")...), "after the end")
	})
	t.Run("data before the archive", func(t *testing.T) {
		// Offsets shifted the way a self-extracting stub would shift them.
		quarantined(t, append([]byte("#!/bin/sh\nexit\n"), good...), "")
	})
	t.Run("listings disagree", func(t *testing.T) {
		bad := append([]byte{}, good...)
		i := bytes.Index(bad, []byte("OEBPS/ch1.xhtml")) // first hit is the local header
		copy(bad[i:], "OEBPS/ch9.xhtml")
		quarantined(t, bad, "listings disagree")
	})
	t.Run("encrypted entry", func(t *testing.T) {
		var b bytes.Buffer
		zw := zip.NewWriter(&b)
		for _, e := range base.entries() {
			w, _ := zw.CreateHeader(&zip.FileHeader{Name: e.name, Method: zip.Store})
			w.Write(e.data)
		}
		w, _ := zw.CreateRaw(&zip.FileHeader{Name: "OEBPS/secret.xhtml", Method: zip.Store, Flags: 1,
			CompressedSize64: 4, UncompressedSize64: 4, CRC32: 0})
		w.Write([]byte("abcd"))
		zw.Close()
		quarantined(t, b.Bytes(), "encrypted entry")
	})
	t.Run("symbolic link", func(t *testing.T) {
		var b bytes.Buffer
		zw := zip.NewWriter(&b)
		for _, e := range base.entries() {
			w, _ := zw.CreateHeader(&zip.FileHeader{Name: e.name, Method: zip.Store})
			w.Write(e.data)
		}
		fh := &zip.FileHeader{Name: "OEBPS/link", Method: zip.Store}
		fh.SetMode(os.ModeSymlink | 0o777)
		w, _ := zw.CreateHeader(fh)
		w.Write([]byte("/etc/passwd"))
		zw.Close()
		quarantined(t, b.Bytes(), "symbolic link")
	})
	t.Run("decompression bomb", func(t *testing.T) {
		es := append(base.entries(), entry{"OEBPS/bomb.bin", make([]byte, 40<<20)})
		quarantined(t, zipOf(t, es), "bomb")
	})
	t.Run("encrypted content", func(t *testing.T) {
		es := append(base.entries(), entry{"META-INF/encryption.xml", []byte(`<encryption xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><EncryptedData xmlns="http://www.w3.org/2001/04/xmlenc#"><EncryptionMethod Algorithm="http://www.w3.org/2001/04/xmlenc#aes128-cbc"/><CipherData><CipherReference URI="OEBPS/ch1.xhtml"/></CipherData></EncryptedData></encryption>`)})
		quarantined(t, zipOf(t, es), "DRM")
	})
	t.Run("not a zip", func(t *testing.T) {
		quarantined(t, []byte("%PDF-1.4 this is not a book at all, just a renamed file......"), "not a ZIP")
	})
}

func TestArchiveCheckerSurvivesGarbage(t *testing.T) {
	good := basicSpec("<p>x</p>").build(t)
	// Flip bytes all over the archive: the tool may reject it, never crash.
	for i := 0; i < len(good); i += 7 {
		bad := append([]byte{}, good...)
		bad[i] ^= 0xff
		Clean(bad, Options{})
	}
	for n := 0; n < len(good); n += 97 {
		Clean(good[:n], Options{})
	}
}

// ---- fonts ----

func TestFontIsRebuilt(t *testing.T) {
	out, _, err := rebuildFont(goregular.TTF)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := sfntTables(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{"fpgm", "prep", "cvt ", "GPOS", "GDEF", "DSIG"} {
		if _, ok := tables[gone]; ok {
			t.Errorf("table %q survived", gone)
		}
	}
	orig, _ := sfnt.Parse(goregular.TTF)
	nf, err := sfnt.Parse(out)
	if err != nil {
		t.Fatal(err)
	}
	if nf.NumGlyphs() != orig.NumGlyphs() {
		t.Errorf("glyph count %d, want %d", nf.NumGlyphs(), orig.NumGlyphs())
	}
	var b sfnt.Buffer
	for _, r := range "AZaz09é€" {
		g0, _ := orig.GlyphIndex(&b, r)
		g1, _ := nf.GlyphIndex(&b, r)
		if g0 != g1 || g0 == 0 {
			t.Errorf("rune %q maps to %d, want %d", r, g1, g0)
		}
	}
	// Rebuilding the rebuilt font must work too.
	if _, _, err := rebuildFont(out); err != nil {
		t.Errorf("second rebuild: %v", err)
	}
	if _, _, err := rebuildFont(goregular.TTF[:len(goregular.TTF)/2]); err == nil {
		t.Error("a truncated font must be refused")
	}
}

func TestFontInBook(t *testing.T) {
	s := basicSpec("<p>x</p>")
	s.items = append(s.items, manifestItem{"f1", "fonts/go.ttf", "application/x-font-ttf"},
		manifestItem{"f2", "fonts/broken.otf", "application/vnd.ms-opentype"})
	s.files["fonts/go.ttf"] = string(goregular.TTF)
	s.files["fonts/broken.otf"] = "OTTO" + strings.Repeat("\x00", 200)
	s.files["style.css"] = `@font-face { font-family: "Go"; src: url(fonts/go.ttf) format("opentype") }
@font-face { font-family: "Broken"; src: url(fonts/broken.otf) }
p { font-family: "Go" }`
	r, files := mustClean(t, s.build(t), Options{})
	if files["OEBPS/fonts/go.ttf"] == string(goregular.TTF) || len(files["OEBPS/fonts/go.ttf"]) == 0 {
		t.Error("font was copied, not rebuilt")
	}
	if !hasEvent(r, "dropped", "OEBPS/fonts/broken.otf", "cannot be rebuilt") {
		t.Errorf("events: %v", r.Events)
	}
	css := files["OEBPS/style.css"]
	if !strings.Contains(css, `src: url("fonts/go.ttf") format("truetype")`) || strings.Contains(css, "Broken") {
		t.Errorf("stylesheet:\n%s", css)
	}
	r2, files2 := mustClean(t, s.build(t), Options{DropFonts: true})
	if _, ok := files2["OEBPS/fonts/go.ttf"]; ok || !hasEvent(r2, "dropped", "OEBPS/fonts/go.ttf", "on request") {
		t.Error("fonts not dropped on request")
	}
}

// ---- command line ----

type cli struct {
	t    *testing.T
	home string
}

func newCLI(t *testing.T) *cli {
	c := &cli{t: t, home: filepath.Join(t.TempDir(), "home")}
	t.Setenv("EPUBCLEAN_HOME", c.home)
	return c
}

func (c *cli) run(args ...string) (int, string) {
	c.t.Helper()
	null, err := os.Open(os.DevNull)
	if err != nil {
		c.t.Fatal(err)
	}
	defer null.Close()
	var out bytes.Buffer
	code := run(args, null, &out, &out)
	return code, out.String()
}

func write(t *testing.T, path string, data []byte) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func sum(t *testing.T, path string) string {
	t.Helper()
	s, err := fileSHA(path)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestInPlaceBackupLedgerAndUndo(t *testing.T) {
	c := newCLI(t)
	lib := filepath.Join(t.TempDir(), "lib")
	dirty := filepath.Join(lib, "Author", "Dirty.epub")
	plain := filepath.Join(lib, ".hidden", "Plain.epub")
	write(t, dirty, basicSpec(`<p>x<script>1</script></p>`).build(t))
	write(t, plain, basicSpec(`<p>y</p>`).build(t))
	before := map[string]string{dirty: sum(t, dirty), plain: sum(t, plain)}

	// Dry run: findings shown, nothing written anywhere.
	code, out := c.run("--dry-run", lib)
	if code != exitFindings || !strings.Contains(out, "would clean") || !strings.Contains(out, "script") {
		t.Fatalf("dry run: code %d\n%s", code, out)
	}
	if sum(t, dirty) != before[dirty] || sum(t, plain) != before[plain] {
		t.Fatal("dry run changed a book")
	}
	if _, err := os.Stat(c.home); !os.IsNotExist(err) {
		t.Fatal("dry run created the store")
	}
	// --dry-run with --yes is still a dry run.
	if c.run("-n", "-y", lib); sum(t, dirty) != before[dirty] {
		t.Fatal("-n -y wrote")
	}
	// No terminal and no --yes: refuse.
	if code, _ := c.run(lib); code != exitFailure || sum(t, dirty) != before[dirty] {
		t.Fatalf("expected refusal without a terminal, got %d", code)
	}

	code, out = c.run("--yes", lib)
	if code != exitFindings {
		t.Fatalf("run: code %d\n%s", code, out)
	}
	after := map[string]string{dirty: sum(t, dirty), plain: sum(t, plain)}
	if after[dirty] == before[dirty] || after[plain] == before[plain] {
		t.Fatal("books were not rewritten")
	}
	runs, _ := os.ReadDir(filepath.Join(c.home, "backups"))
	if len(runs) != 1 {
		t.Fatalf("want one run folder, got %d", len(runs))
	}
	backup := filepath.Join(c.home, "backups", runs[0].Name(), dirty) + ".orig"
	if sum(t, backup) != before[dirty] {
		t.Fatal("backup does not match the original")
	}
	if fi, _ := os.Stat(c.home); fi.Mode().Perm() != 0o700 {
		t.Errorf("store mode %v, want owner-only", fi.Mode().Perm())
	}
	leftovers, _ := filepath.Glob(filepath.Join(lib, "*", ".epubclean-*"))
	if len(leftovers) != 0 {
		t.Errorf("temporary files left behind: %v", leftovers)
	}

	// Second run: everything is in the ledger, nothing changes.
	code, out = c.run("--yes", lib)
	if code != exitClean || !strings.Contains(out, "already cleaned") {
		t.Fatalf("second run: code %d\n%s", code, out)
	}
	if sum(t, dirty) != after[dirty] || sum(t, plain) != after[plain] {
		t.Fatal("second run changed a book")
	}
	if runs, _ := os.ReadDir(filepath.Join(c.home, "backups")); len(runs) != 1 {
		t.Fatal("second run made a backup")
	}

	// Undo puts the same bytes back and forgets the books.
	if code, out := c.run("--undo", "--yes"); code != exitClean {
		t.Fatalf("undo: code %d\n%s", code, out)
	}
	if sum(t, dirty) != before[dirty] || sum(t, plain) != before[plain] {
		t.Fatal("undo did not restore the originals")
	}
	if code, out := c.run("--dry-run", lib); code != exitFindings || !strings.Contains(out, "would clean") {
		t.Fatalf("after undo the books should be cleanable again: %d\n%s", code, out)
	}
	if code, _ := c.run("--undo", "--yes"); code != exitFailure {
		t.Error("a second undo should find nothing to undo")
	}
}

func TestOutDirLeavesOriginals(t *testing.T) {
	c := newCLI(t)
	tmp := t.TempDir()
	lib := filepath.Join(tmp, "lib")
	a := filepath.Join(lib, "sub", "A.epub")
	single := filepath.Join(tmp, "Single.epub")
	write(t, a, basicSpec(`<p>a</p>`).build(t))
	write(t, single, basicSpec(`<p>s</p>`).build(t))
	out := filepath.Join(lib, "cleaned") // inside an input: must be skipped on later runs
	ha := sum(t, a)

	code, text := c.run("-y", "-o", out, lib, single)
	if code != exitClean {
		t.Fatalf("code %d\n%s", code, text)
	}
	if sum(t, a) != ha {
		t.Fatal("original changed")
	}
	for _, p := range []string{filepath.Join(out, "lib", "sub", "A.epub"), filepath.Join(out, "Single.epub")} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("missing output %s", p)
		}
	}
	if _, err := os.Stat(filepath.Join(c.home, "backups")); !os.IsNotExist(err) {
		t.Error("--out must not create backups")
	}
	// Same run again: outputs exist, so the run stops before writing.
	if code, _ := c.run("-y", "-o", out, lib, single); code != exitFailure {
		t.Errorf("existing outputs should stop the run, got %d", code)
	}
	// Two inputs with the same name collide.
	other := filepath.Join(tmp, "elsewhere", "Single.epub")
	write(t, other, basicSpec(`<p>o</p>`).build(t))
	if code, text := c.run("-y", "-o", filepath.Join(tmp, "o2"), single, other); code != exitFailure || !strings.Contains(text, "both be written") {
		t.Errorf("collision not caught: %d\n%s", code, text)
	}
}

func TestOtherFilesAreReportedAndNeverModified(t *testing.T) {
	c := newCLI(t)
	lib := t.TempDir()
	pdf := filepath.Join(lib, "Fake.epub")
	exe := filepath.Join(lib, "setup.exe")
	bomb := filepath.Join(lib, "Tampered.epub")
	real := filepath.Join(lib, "no-extension")
	write(t, pdf, []byte("%PDF-1.4 pretending to be a book"))
	write(t, exe, []byte("MZ\x90\x00 program"))
	write(t, bomb, zipOf(t, append(basicSpec("<p>x</p>").entries(), entry{"../x", []byte("x")})))
	write(t, real, basicSpec("<p>found by content</p>").build(t))
	os.Symlink(real, filepath.Join(lib, "link.epub"))
	sums := map[string]string{pdf: sum(t, pdf), exe: sum(t, exe), bomb: sum(t, bomb)}
	realBefore := sum(t, real)

	code, out := c.run("-y", lib)
	if code != exitAttention {
		t.Fatalf("code %d\n%s", code, out)
	}
	for _, want := range []string{"not a book (PDF document)", "quarantined", "symbolic link, not followed", "3 files checked"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	for p, s := range sums {
		if sum(t, p) != s {
			t.Errorf("%s was modified", p)
		}
	}
	if sum(t, real) == realBefore {
		t.Error("a book without the .epub extension was not cleaned")
	}
	// Files in a directory that are not EPUBs are passed over in silence.
	if strings.Contains(out, "setup.exe") {
		t.Errorf("an unrelated file was reported:\n%s", out)
	}

	// Named directly, an unsupported file is an error and nothing is done.
	other := filepath.Join(t.TempDir(), "Good.epub")
	write(t, other, basicSpec("<p>z</p>").build(t))
	before := sum(t, other)
	for _, bad := range []string{exe, pdf} {
		code, out := c.run("-y", other, bad)
		if code != exitFailure || !strings.Contains(out, "is not an EPUB") || sum(t, other) != before {
			t.Errorf("%s: code %d\n%s", bad, code, out)
		}
	}
}

func TestUsageErrors(t *testing.T) {
	c := newCLI(t)
	for _, args := range [][]string{{}, {"-i", "-y", "x"}, {"--bogus", "x"}, {"-o"}, {"--undo", "run", "extra"}} {
		if code, _ := c.run(args...); code != exitFailure {
			t.Errorf("%v: code %d, want failure", args, code)
		}
	}
	if code, out := c.run("--version"); code != 0 || !strings.Contains(out, version) {
		t.Error("--version")
	}
	if code, out := c.run("--help"); code != 0 || !strings.Contains(out, "--no-web-links") {
		t.Error("--help")
	}
}

func TestTerminalEscapesAreStripped(t *testing.T) {
	got := safeText("a\x1b[31mred\x1b]0;title\x07\u202eb\r\n")
	if strings.ContainsAny(got, "\x1b\x07\r\n\u202e") {
		t.Errorf("unsafe output %q", got)
	}
}
