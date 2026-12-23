package main

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"sort"
	"strings"
	"unicode/utf16"

	"golang.org/x/image/font"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
)

// A font is never copied. Its glyph outlines, widths, character map, names,
// kerning pairs and standard ligatures are read out and a new TrueType file
// is written from them. Hinting programs, layout programs and every table
// not listed here do not exist in the output.

const (
	maxFontSize  = 32 << 20
	maxKernPairs = 60000
	maxLigatures = 5000
)

var be = binary.BigEndian

type gpt struct {
	x, y int
	on   bool
}

type glyph struct {
	contours               [][]gpt
	adv                    int
	xMin, yMin, xMax, yMax int
	points                 int
}

type ligature struct {
	first uint16
	rest  []uint16
	out   uint16
}

// sfntTables reads the table directory of a font file.
func sfntTables(d []byte) (map[string][]byte, error) {
	if len(d) < 12 {
		return nil, errors.New("truncated font")
	}
	n := int(be.Uint16(d[4:]))
	if 12+16*n > len(d) {
		return nil, errors.New("truncated font")
	}
	t := map[string][]byte{}
	for i := 0; i < n; i++ {
		r := d[12+16*i:]
		off, ln := uint64(be.Uint32(r[8:])), uint64(be.Uint32(r[12:]))
		if off+ln > uint64(len(d)) {
			return nil, errors.New("font table outside the file")
		}
		t[string(r[:4])] = d[off : off+ln]
	}
	return t, nil
}

// unwoff unpacks a WOFF 1.0 container into its tables.
func unwoff(d []byte) (flavor uint32, tables map[string][]byte, err error) {
	if len(d) < 44 {
		return 0, nil, errors.New("truncated font")
	}
	flavor = be.Uint32(d[4:])
	n := int(be.Uint16(d[12:]))
	if 44+20*n > len(d) {
		return 0, nil, errors.New("truncated font")
	}
	tables = map[string][]byte{}
	total := uint64(0)
	for i := 0; i < n; i++ {
		r := d[44+20*i:]
		off, cl, ol := uint64(be.Uint32(r[4:])), uint64(be.Uint32(r[8:])), uint64(be.Uint32(r[12:]))
		total += ol
		if off+cl > uint64(len(d)) || ol > maxFontSize || total > 2*maxFontSize || cl > ol {
			return 0, nil, errors.New("font table outside the file")
		}
		raw := d[off : off+cl]
		if cl < ol {
			zr, err := zlib.NewReader(bytes.NewReader(raw))
			if err != nil {
				return 0, nil, errors.New("damaged compressed table")
			}
			raw, err = io.ReadAll(io.LimitReader(zr, int64(ol)+1))
			if err != nil || uint64(len(raw)) != ol {
				return 0, nil, errors.New("damaged compressed table")
			}
		}
		tables[string(r[:4])] = raw
	}
	return flavor, tables, nil
}

// assemble writes an sfnt file from tables.
func assemble(flavor uint32, tables map[string][]byte) []byte {
	tags := make([]string, 0, len(tables))
	for t := range tables {
		tags = append(tags, t)
	}
	sort.Strings(tags)
	n := len(tags)
	es, sr := 0, 1
	for sr*2 <= n {
		sr *= 2
		es++
	}
	out := make([]byte, 12+16*n)
	be.PutUint32(out, flavor)
	be.PutUint16(out[4:], uint16(n))
	be.PutUint16(out[6:], uint16(sr*16))
	be.PutUint16(out[8:], uint16(es))
	be.PutUint16(out[10:], uint16(n*16-sr*16))
	for i, t := range tags {
		data := tables[t]
		rec := out[12+16*i:]
		copy(rec, t)
		be.PutUint32(rec[4:], tableSum(data))
		be.PutUint32(rec[8:], uint32(len(out)))
		be.PutUint32(rec[12:], uint32(len(data)))
		out = append(out, data...)
		for len(out)%4 != 0 {
			out = append(out, 0)
		}
	}
	return out
}

func tableSum(d []byte) uint32 {
	var s uint32
	for i := 0; i+4 <= len(d); i += 4 {
		s += be.Uint32(d[i:])
	}
	if r := len(d) % 4; r != 0 {
		var last [4]byte
		copy(last[:], d[len(d)-r:])
		s += be.Uint32(last[:])
	}
	return s
}

var sourceTables = []string{"cmap", "head", "hhea", "hmtx", "maxp", "glyf", "loca", "CFF ", "name", "post", "OS/2", "kern", "GPOS"}

func r26(v fixed.Int26_6) int { return int((v + 32) >> 6) }

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func rebuildFont(data []byte) (out []byte, warn string, err error) {
	if len(data) > maxFontSize {
		return nil, "", errors.New("font is too large")
	}
	var all map[string][]byte
	flavor := uint32(0x00010000)
	switch sniff(data) {
	case "woff":
		flavor, all, err = unwoff(data)
	case "sfnt":
		flavor = be.Uint32(data)
		all, err = sfntTables(data)
	default:
		return nil, "", errors.New("not a TrueType or OpenType font")
	}
	if err != nil {
		return nil, "", err
	}
	if flavor == 0x74727565 { // 'true'
		flavor = 0x00010000
	}
	pick := map[string][]byte{}
	for _, t := range sourceTables {
		if d, ok := all[t]; ok {
			pick[t] = d
		}
	}
	if _, ok := all["CFF2"]; ok {
		return nil, "", errors.New("CFF2 outlines are not supported")
	}
	f, err := sfnt.Parse(assemble(flavor, pick))
	if err != nil {
		// Positioning tables in unsupported formats: read the font without.
		delete(pick, "GPOS")
		if f, err = sfnt.Parse(assemble(flavor, pick)); err != nil {
			return nil, "", errors.New("font cannot be parsed")
		}
	}
	n, upem := f.NumGlyphs(), int(f.UnitsPerEm())
	if n < 1 || n > 65535 || upem < 16 || upem > 16384 {
		return nil, "", errors.New("unreasonable font header")
	}
	ppem := fixed.Int26_6(upem << 6)
	var buf sfnt.Buffer
	_, cubic := pick["CFF "]

	// Outlines and widths.
	glyphs := make([]glyph, n)
	failed := 0
	for i := 0; i < n; i++ {
		g := &glyphs[i]
		if a, err := f.GlyphAdvance(&buf, sfnt.GlyphIndex(i), ppem, font.HintingNone); err == nil {
			g.adv = clamp(r26(a), 0, 65535)
		}
		segs, err := f.LoadGlyph(&buf, sfnt.GlyphIndex(i), ppem, nil)
		if err != nil {
			failed++
			continue
		}
		if err := g.fromSegments(segs, cubic); err != nil {
			return nil, "", err
		}
	}
	if failed > n/20 {
		return nil, "", errors.New("glyph outlines cannot be read")
	}

	// Character map.
	type mapping struct {
		r rune
		g uint16
	}
	var cm []mapping
	complexScript := 0
	for r := rune(0x20); r <= 0x10FFFF; r++ {
		if r >= 0xD800 && r <= 0xDFFF {
			r = 0xDFFF
			continue
		}
		gi, err := f.GlyphIndex(&buf, r)
		if err != nil || gi == 0 || int(gi) >= n {
			continue
		}
		cm = append(cm, mapping{r, uint16(gi)})
		if (r >= 0x0590 && r <= 0x08FF) || (r >= 0x0900 && r <= 0x0FFF) || (r >= 0x1000 && r <= 0x109F) ||
			(r >= 0x1780 && r <= 0x18AF) || (r >= 0xFB50 && r <= 0xFDFF) {
			complexScript++
		}
	}
	if len(cm) == 0 {
		return nil, "", errors.New("font has no usable character map")
	}
	if complexScript >= 20 {
		return nil, "", errors.New("it serves a script that needs layout rules")
	}

	// Kerning between the glyphs of alphabetic scripts.
	var kernGlyphs []uint16
	seen := map[uint16]bool{}
	for _, m := range cm {
		if (m.r <= 0x024F || (m.r >= 0x0370 && m.r <= 0x052F) || (m.r >= 0x2010 && m.r <= 0x203A)) && !seen[m.g] && len(kernGlyphs) < 700 {
			seen[m.g] = true
			kernGlyphs = append(kernGlyphs, m.g)
		}
	}
	sort.Slice(kernGlyphs, func(i, j int) bool { return kernGlyphs[i] < kernGlyphs[j] })
	type kpair struct {
		l, r uint16
		v    int16
	}
	var kerns []kpair
	// When a font has both positioning tables, the library reads only GPOS;
	// a second view without it reaches the pairs in the kern table.
	var fk *sfnt.Font
	if pick["GPOS"] != nil && pick["kern"] != nil {
		p2 := map[string][]byte{}
		for tag, d := range pick {
			if tag != "GPOS" {
				p2[tag] = d
			}
		}
		fk, _ = sfnt.Parse(assemble(flavor, p2))
	}
	func() {
		defer func() { recover() }()
		for _, l := range kernGlyphs {
			for _, r := range kernGlyphs {
				k, err := f.Kern(&buf, sfnt.GlyphIndex(l), sfnt.GlyphIndex(r), ppem, font.HintingNone)
				if (err != nil || k == 0) && fk != nil {
					k, err = fk.Kern(&buf, sfnt.GlyphIndex(l), sfnt.GlyphIndex(r), ppem, font.HintingNone)
				}
				if err != nil || k == 0 {
					continue
				}
				if v := clamp(r26(k), -upem, upem); v != 0 && len(kerns) < maxKernPairs {
					kerns = append(kerns, kpair{l, r, int16(v)})
				}
			}
		}
	}()

	// Apple's layout of the kern table, which the library does not read.
	if k := all["kern"]; len(k) >= 24 && be.Uint32(k) == 0x00010000 && be.Uint32(k[4:]) >= 1 {
		cov, np := be.Uint16(k[12:]), int(be.Uint16(k[16:]))
		if cov&0xE0FF == 0 && 24+6*np <= len(k) { // horizontal, format 0
			have := map[uint32]bool{}
			for _, kp := range kerns {
				have[uint32(kp.l)<<16|uint32(kp.r)] = true
			}
			for i := 0; i < np && len(kerns) < maxKernPairs; i++ {
				e := k[24+6*i:]
				l, r, v := be.Uint16(e), be.Uint16(e[2:]), clamp(int(int16(be.Uint16(e[4:]))), -upem, upem)
				if int(l) < n && int(r) < n && v != 0 && !have[uint32(l)<<16|uint32(r)] {
					have[uint32(l)<<16|uint32(r)] = true
					kerns = append(kerns, kpair{l, r, int16(v)})
				}
			}
		}
	}
	sort.Slice(kerns, func(i, j int) bool {
		return uint32(kerns[i].l)<<16|uint32(kerns[i].r) < uint32(kerns[j].l)<<16|uint32(kerns[j].r)
	})

	ligs := readLigatures(all["GSUB"], n)

	// Vertical metrics and style.
	m, _ := f.Metrics(&buf, ppem, font.HintingNone)
	asc, desc := clamp(r26(m.Ascent), 0, 32000), clamp(r26(m.Descent), 0, 32000)
	gap := clamp(r26(m.Height)-asc-desc, 0, 32000)
	xh, capH := clamp(r26(m.XHeight), 0, 32000), clamp(r26(m.CapHeight), 0, 32000)
	weight, width, bold, italic := 400, 5, false, false
	if os2 := all["OS/2"]; len(os2) >= 64 {
		weight = clamp(int(be.Uint16(os2[4:])), 1, 1000)
		width = clamp(int(be.Uint16(os2[6:])), 1, 9)
		sel := be.Uint16(os2[62:])
		italic, bold = sel&1 != 0, sel&0x20 != 0
	}
	if head := all["head"]; len(head) >= 46 {
		mac := be.Uint16(head[44:])
		bold, italic = bold || mac&1 != 0, italic || mac&2 != 0
	}
	italicAngle, ulPos, ulThick, fixedPitch := 0.0, -upem/10, upem/20, false
	if p := f.PostTable(); p != nil {
		if !math.IsNaN(p.ItalicAngle) && math.Abs(p.ItalicAngle) < 90 {
			italicAngle = p.ItalicAngle
		}
		ulPos, ulThick, fixedPitch = int(p.UnderlinePosition), int(p.UnderlineThickness), p.IsFixedPitch
	}
	name := func(id sfnt.NameID, def string) string {
		s, err := f.Name(&buf, id)
		if err != nil {
			return def
		}
		s = strings.TrimSpace(strings.Map(func(r rune) rune {
			if r < 0x20 || r == 0x7f || r > 0xFFFF || r == 0xFFFD {
				return -1
			}
			return r
		}, s))
		if len([]rune(s)) > 63 {
			s = string([]rune(s)[:63])
		}
		if s == "" {
			return def
		}
		return s
	}
	family := name(sfnt.NameIDFamily, "Book Font")
	sub := name(sfnt.NameIDSubfamily, "Regular")
	full := name(sfnt.NameIDFull, family+" "+sub)
	ps := strings.Map(func(r rune) rune {
		if r <= 0x20 || r >= 0x7f || strings.ContainsRune("[](){}<>/%", r) {
			return -1
		}
		return r
	}, name(sfnt.NameIDPostScript, family+"-"+sub))
	if ps == "" {
		ps = "BookFont"
	}

	// ---- Write the new font. ----
	t := map[string][]byte{}

	var glyf, loca bytes.Buffer
	maxPts, maxCont := 0, 0
	gxMin, gyMin, gxMax, gyMax := 0, 0, 0, 0
	advMax, minLSB, minRSB, maxExtent := 0, 0, 0, 0
	firstBox := true
	var sumAdv, nAdv int
	hmtx := make([]byte, 4*n)
	for i := range glyphs {
		g := &glyphs[i]
		binary.Write(&loca, be, uint32(glyf.Len()))
		be.PutUint16(hmtx[4*i:], uint16(g.adv))
		be.PutUint16(hmtx[4*i+2:], uint16(int16(g.xMin)))
		if g.adv > advMax {
			advMax = g.adv
		}
		if g.adv > 0 {
			sumAdv += g.adv
			nAdv++
		}
		if len(g.contours) == 0 {
			continue
		}
		if g.points > maxPts {
			maxPts = g.points
		}
		if len(g.contours) > maxCont {
			maxCont = len(g.contours)
		}
		rsb := g.adv - g.xMax
		if firstBox {
			gxMin, gyMin, gxMax, gyMax = g.xMin, g.yMin, g.xMax, g.yMax
			minLSB, minRSB, maxExtent = g.xMin, rsb, g.xMax
			firstBox = false
		} else {
			gxMin, gyMin = min(gxMin, g.xMin), min(gyMin, g.yMin)
			gxMax, gyMax = max(gxMax, g.xMax), max(gyMax, g.yMax)
			minLSB, minRSB, maxExtent = min(minLSB, g.xMin), min(minRSB, rsb), max(maxExtent, g.xMax)
		}
		glyf.Write(g.encode())
		for glyf.Len()%4 != 0 {
			glyf.WriteByte(0)
		}
	}
	binary.Write(&loca, be, uint32(glyf.Len()))
	if glyf.Len() == 0 {
		glyf.Write([]byte{0, 0, 0, 0})
	}
	t["glyf"], t["loca"], t["hmtx"] = glyf.Bytes(), loca.Bytes(), hmtx

	i16 := func(v int) uint16 { return uint16(int16(clamp(v, -32768, 32767))) }
	macStyle := uint16(0)
	if bold {
		macStyle |= 1
	}
	if italic {
		macStyle |= 2
	}
	head := make([]byte, 54)
	be.PutUint32(head[0:], 0x00010000)
	be.PutUint32(head[4:], 0x00010000)
	be.PutUint32(head[12:], 0x5F0F3CF5)
	be.PutUint16(head[16:], 0x0003)
	be.PutUint16(head[18:], uint16(upem))
	be.PutUint16(head[36:], i16(gxMin))
	be.PutUint16(head[38:], i16(gyMin))
	be.PutUint16(head[40:], i16(gxMax))
	be.PutUint16(head[42:], i16(gyMax))
	be.PutUint16(head[44:], macStyle)
	be.PutUint16(head[46:], 8)
	be.PutUint16(head[48:], 2)
	be.PutUint16(head[50:], 1)
	t["head"] = head

	hhea := make([]byte, 36)
	be.PutUint32(hhea[0:], 0x00010000)
	be.PutUint16(hhea[4:], i16(asc))
	be.PutUint16(hhea[6:], i16(-desc))
	be.PutUint16(hhea[8:], i16(gap))
	be.PutUint16(hhea[10:], uint16(advMax))
	be.PutUint16(hhea[12:], i16(minLSB))
	be.PutUint16(hhea[14:], i16(minRSB))
	be.PutUint16(hhea[16:], i16(maxExtent))
	be.PutUint16(hhea[18:], 1)
	be.PutUint16(hhea[34:], uint16(n))
	t["hhea"] = hhea

	maxp := make([]byte, 32)
	be.PutUint32(maxp[0:], 0x00010000)
	be.PutUint16(maxp[4:], uint16(n))
	be.PutUint16(maxp[6:], uint16(maxPts))
	be.PutUint16(maxp[8:], uint16(maxCont))
	be.PutUint16(maxp[14:], 1)
	t["maxp"] = maxp

	post := make([]byte, 32)
	be.PutUint32(post[0:], 0x00030000)
	be.PutUint32(post[4:], uint32(int32(italicAngle*65536)))
	be.PutUint16(post[8:], i16(ulPos))
	be.PutUint16(post[10:], i16(ulThick))
	if fixedPitch {
		be.PutUint32(post[12:], 1)
	}
	t["post"] = post

	t["gasp"] = []byte{0, 1, 0, 1, 0xff, 0xff, 0, 0x0a}

	// name
	names := []struct {
		id uint16
		s  string
	}{{1, family}, {2, sub}, {3, full + " (rebuilt)"}, {4, full}, {5, "Version 1.0"}, {6, ps}}
	var nrec, nstr bytes.Buffer
	for _, nm := range names {
		u := utf16.Encode([]rune(nm.s))
		binary.Write(&nrec, be, []uint16{3, 1, 0x0409, nm.id, uint16(2 * len(u)), uint16(nstr.Len())})
		binary.Write(&nstr, be, u)
	}
	nameT := make([]byte, 6)
	be.PutUint16(nameT[2:], uint16(len(names)))
	be.PutUint16(nameT[4:], uint16(6+nrec.Len()))
	t["name"] = append(append(nameT, nrec.Bytes()...), nstr.Bytes()...)

	// cmap
	type group struct{ start, end, gid uint32 }
	var groups []group
	for _, mp := range cm {
		if k := len(groups) - 1; k >= 0 && groups[k].end+1 == uint32(mp.r) && groups[k].gid+(groups[k].end-groups[k].start)+1 == uint32(mp.g) {
			groups[k].end++
			continue
		}
		groups = append(groups, group{uint32(mp.r), uint32(mp.r), uint32(mp.g)})
	}
	var bmp []group
	astral := false
	for _, g := range groups {
		if g.start >= 0xFFFF {
			astral = true
			continue
		}
		if g.end >= 0xFFFF {
			astral = true
			g.end = 0xFFFE
		}
		bmp = append(bmp, g)
	}
	var fmt4, fmt12 []byte
	if len(bmp) < 8000 {
		bmp = append(bmp, group{0xFFFF, 0xFFFF, 0})
		sc := len(bmp)
		es, sr := 0, 1
		for sr*2 <= sc {
			sr *= 2
			es++
		}
		var w bytes.Buffer
		binary.Write(&w, be, []uint16{4, uint16(16 + 8*sc), 0, uint16(2 * sc), uint16(2 * sr), uint16(es), uint16(2*sc - 2*sr)})
		for _, g := range bmp {
			binary.Write(&w, be, uint16(g.end))
		}
		binary.Write(&w, be, uint16(0))
		for _, g := range bmp {
			binary.Write(&w, be, uint16(g.start))
		}
		for i, g := range bmp {
			d := uint16(g.gid - g.start)
			if i == sc-1 {
				d = 1
			}
			binary.Write(&w, be, d)
		}
		w.Write(make([]byte, 2*sc))
		fmt4 = w.Bytes()
	}
	if astral || fmt4 == nil {
		var w bytes.Buffer
		binary.Write(&w, be, []uint16{12, 0})
		binary.Write(&w, be, []uint32{uint32(16 + 12*len(groups)), 0, uint32(len(groups))})
		for _, g := range groups {
			binary.Write(&w, be, []uint32{g.start, g.end, g.gid})
		}
		fmt12 = w.Bytes()
	}
	type enc struct {
		plat, enc uint16
		is12      bool
	}
	var encs []enc
	if fmt4 != nil {
		encs = append(encs, enc{0, 3, false})
	}
	if fmt12 != nil {
		encs = append(encs, enc{0, 4, true})
	}
	if fmt4 != nil {
		encs = append(encs, enc{3, 1, false})
	}
	if fmt12 != nil {
		encs = append(encs, enc{3, 10, true})
	}
	var cmapT bytes.Buffer
	binary.Write(&cmapT, be, []uint16{0, uint16(len(encs))})
	off4 := 4 + 8*len(encs)
	off12 := off4 + len(fmt4)
	for _, e := range encs {
		o := off4
		if e.is12 {
			o = off12
		}
		binary.Write(&cmapT, be, []uint16{e.plat, e.enc})
		binary.Write(&cmapT, be, uint32(o))
	}
	cmapT.Write(fmt4)
	cmapT.Write(fmt12)
	t["cmap"] = cmapT.Bytes()

	// kern: one subtable. Above 10,920 pairs its 16-bit length field wraps,
	// which is the convention large fonts already rely on.
	if len(kerns) > 0 {
		np := len(kerns)
		es, sr := 0, 1
		for sr*2 <= np {
			sr *= 2
			es++
		}
		var w bytes.Buffer
		binary.Write(&w, be, []uint16{0, 1, 0, uint16(14 + 6*np), 0x0001, uint16(np), uint16(sr * 6), uint16(es), uint16(np*6 - sr*6)})
		for _, k := range kerns {
			binary.Write(&w, be, []uint16{k.l, k.r, uint16(k.v)})
		}
		t["kern"] = w.Bytes()
	}

	maxContext := 0
	if len(kerns) > 0 {
		maxContext = 2
	}
	if len(ligs) > 0 {
		gsub, longest := writeLigatures(ligs)
		t["GSUB"] = gsub
		maxContext = max(maxContext, longest)
	}

	os2 := make([]byte, 96)
	be.PutUint16(os2[0:], 4)
	if nAdv > 0 {
		be.PutUint16(os2[2:], i16(sumAdv/nAdv))
	}
	be.PutUint16(os2[4:], uint16(weight))
	be.PutUint16(os2[6:], uint16(width))
	be.PutUint16(os2[10:], i16(upem*65/100))
	be.PutUint16(os2[12:], i16(upem*60/100))
	be.PutUint16(os2[16:], i16(upem*75/1000))
	be.PutUint16(os2[18:], i16(upem*65/100))
	be.PutUint16(os2[20:], i16(upem*60/100))
	be.PutUint16(os2[24:], i16(upem*35/100))
	be.PutUint16(os2[26:], i16(max(ulThick, 1)))
	be.PutUint16(os2[28:], i16(max(xh, upem/2)*6/10))
	be.PutUint32(os2[42:], 1)
	copy(os2[58:], "    ")
	sel := uint16(0x80)
	if italic {
		sel |= 1
	}
	if bold {
		sel |= 0x20
	}
	if !bold && !italic {
		sel |= 0x40
	}
	be.PutUint16(os2[62:], sel)
	be.PutUint16(os2[64:], uint16(min(int(cm[0].r), 0xFFFF)))
	be.PutUint16(os2[66:], uint16(min(int(cm[len(cm)-1].r), 0xFFFF)))
	be.PutUint16(os2[68:], i16(asc))
	be.PutUint16(os2[70:], i16(-desc))
	be.PutUint16(os2[72:], i16(gap))
	be.PutUint16(os2[74:], uint16(clamp(max(asc, gyMax), 0, 65535)))
	be.PutUint16(os2[76:], uint16(clamp(max(desc, -gyMin), 0, 65535)))
	be.PutUint32(os2[78:], 1)
	be.PutUint16(os2[86:], i16(xh))
	be.PutUint16(os2[88:], i16(capH))
	be.PutUint16(os2[92:], 32)
	be.PutUint16(os2[94:], uint16(maxContext))
	t["OS/2"] = os2

	out = assemble(0x00010000, t)
	// Whole-file checksum goes into the head table.
	tags := make([]string, 0, len(t))
	for tag := range t {
		tags = append(tags, tag)
	}
	sort.Strings(tags)
	for i, tag := range tags {
		if tag == "head" {
			off := be.Uint32(out[12+16*i+8:])
			be.PutUint32(out[off+8:], 0xB1B0AFBA-tableSum(out))
		}
	}

	// Self-check: the new font must read back with the same character map,
	// widths and outline extents.
	nf, err := sfnt.Parse(out)
	if err != nil || nf.NumGlyphs() != n {
		return nil, "", errors.New("rebuilt font failed its check")
	}
	var nb sfnt.Buffer
	for _, mp := range cm {
		if gi, err := nf.GlyphIndex(&nb, mp.r); err != nil || uint16(gi) != mp.g {
			return nil, "", errors.New("rebuilt font failed its character-map check")
		}
	}
	tol := 2
	if cubic {
		tol = upem / 8
	}
	for i := range glyphs {
		g := &glyphs[i]
		a, err := nf.GlyphAdvance(&nb, sfnt.GlyphIndex(i), ppem, font.HintingNone)
		if err != nil || r26(a) != g.adv {
			return nil, "", errors.New("rebuilt font failed its width check")
		}
		segs, err := nf.LoadGlyph(&nb, sfnt.GlyphIndex(i), ppem, nil)
		if err != nil {
			return nil, "", errors.New("rebuilt font failed its outline check")
		}
		var back glyph
		if err := back.fromSegments(segs, false); err != nil || len(back.contours) != len(g.contours) ||
			abs(back.xMin-g.xMin) > tol || abs(back.xMax-g.xMax) > tol || abs(back.yMin-g.yMin) > tol || abs(back.yMax-g.yMax) > tol {
			return nil, "", errors.New("rebuilt font failed its outline check")
		}
	}
	if _, ok := all["fvar"]; ok {
		warn = "variable font flattened to its default style"
	}
	return out, warn, nil
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// fromSegments converts drawing segments into TrueType contours. Cubic
// curves are approximated by four quadratic curves each.
func (g *glyph) fromSegments(segs sfnt.Segments, reverse bool) error {
	var cur []gpt
	var last [2]float64
	flush := func() {
		if n := len(cur); n > 1 && cur[n-1].on && cur[0].on && cur[n-1].x == cur[0].x && cur[n-1].y == cur[0].y {
			cur = cur[:n-1]
		}
		if len(cur) >= 2 {
			if reverse {
				for i, j := 1, len(cur)-1; i < j; i, j = i+1, j-1 {
					cur[i], cur[j] = cur[j], cur[i]
				}
			}
			g.contours = append(g.contours, cur)
			g.points += len(cur)
		}
		cur = nil
	}
	pt := func(x, y float64, on bool) {
		cur = append(cur, gpt{int(math.Floor(x/64 + 0.5)), int(math.Floor(-y/64 + 0.5)), on})
		last = [2]float64{x, y}
	}
	xy := func(p fixed.Point26_6) (float64, float64) { return float64(p.X), float64(p.Y) }
	for _, s := range segs {
		switch s.Op {
		case sfnt.SegmentOpMoveTo:
			flush()
			x, y := xy(s.Args[0])
			pt(x, y, true)
		case sfnt.SegmentOpLineTo:
			x, y := xy(s.Args[0])
			pt(x, y, true)
		case sfnt.SegmentOpQuadTo:
			cx, cy := xy(s.Args[0])
			x, y := xy(s.Args[1])
			pt(cx, cy, false)
			pt(x, y, true)
		case sfnt.SegmentOpCubeTo:
			p0 := last
			x1, y1 := xy(s.Args[0])
			x2, y2 := xy(s.Args[1])
			x3, y3 := xy(s.Args[2])
			type cub [4][2]float64
			split := func(c cub) (cub, cub) {
				mid := func(a, b [2]float64) [2]float64 { return [2]float64{(a[0] + b[0]) / 2, (a[1] + b[1]) / 2} }
				ab, bc, cd := mid(c[0], c[1]), mid(c[1], c[2]), mid(c[2], c[3])
				abc, bcd := mid(ab, bc), mid(bc, cd)
				m := mid(abc, bcd)
				return cub{c[0], ab, abc, m}, cub{m, bcd, cd, c[3]}
			}
			a, b := split(cub{p0, {x1, y1}, {x2, y2}, {x3, y3}})
			a1, a2 := split(a)
			b1, b2 := split(b)
			for _, c := range []cub{a1, a2, b1, b2} {
				qx := (3*(c[1][0]+c[2][0]) - c[0][0] - c[3][0]) / 4
				qy := (3*(c[1][1]+c[2][1]) - c[0][1] - c[3][1]) / 4
				pt(qx, qy, false)
				pt(c[3][0], c[3][1], true)
			}
		}
	}
	flush()
	if g.points > 60000 || len(g.contours) > 30000 {
		return errors.New("glyph is unreasonably complex")
	}
	first := true
	for _, c := range g.contours {
		for _, p := range c {
			if p.x < -16384 || p.x > 16383 || p.y < -16384 || p.y > 16383 {
				return errors.New("glyph coordinates out of range")
			}
			if first {
				g.xMin, g.xMax, g.yMin, g.yMax = p.x, p.x, p.y, p.y
				first = false
			}
			g.xMin, g.xMax = min(g.xMin, p.x), max(g.xMax, p.x)
			g.yMin, g.yMax = min(g.yMin, p.y), max(g.yMax, p.y)
		}
	}
	return nil
}

// encode writes a simple-glyph record without instructions.
func (g *glyph) encode() []byte {
	var w bytes.Buffer
	binary.Write(&w, be, []int16{int16(len(g.contours)), int16(g.xMin), int16(g.yMin), int16(g.xMax), int16(g.yMax)})
	end := -1
	for _, c := range g.contours {
		end += len(c)
		binary.Write(&w, be, uint16(end))
	}
	binary.Write(&w, be, uint16(0)) // no instructions
	var flags, xs, ys []byte
	px, py := 0, 0
	for _, c := range g.contours {
		for _, p := range c {
			var fl byte
			if p.on {
				fl = 1
			}
			coord := func(d int, short, same byte, out *[]byte) {
				switch {
				case d == 0:
					fl |= same
				case d >= -255 && d <= 255:
					fl |= short
					if d > 0 {
						fl |= same
					} else {
						d = -d
					}
					*out = append(*out, byte(d))
				default:
					*out = append(*out, byte(uint16(int16(d))>>8), byte(uint16(int16(d))))
				}
			}
			coord(p.x-px, 0x02, 0x10, &xs)
			coord(p.y-py, 0x04, 0x20, &ys)
			px, py = p.x, p.y
			flags = append(flags, fl)
		}
	}
	w.Write(flags)
	w.Write(xs)
	w.Write(ys)
	return w.Bytes()
}

// readLigatures extracts the standard ligatures ('liga' feature) from a
// GSUB table. Every offset is bounds-checked; anything odd ends the read.
func readLigatures(d []byte, numGlyphs int) (ligs []ligature) {
	defer func() {
		if recover() != nil {
			ligs = nil
		}
	}()
	if len(d) < 10 {
		return nil
	}
	u16 := func(o int) int { return int(be.Uint16(d[o:])) }
	featList, lookList := u16(6), u16(8)
	want := map[int]bool{}
	for i, n := 0, u16(featList); i < n; i++ {
		rec := featList + 2 + 6*i
		if string(d[rec:rec+4]) != "liga" {
			continue
		}
		ft := featList + u16(rec+4)
		for k, c := 0, u16(ft+2); k < c; k++ {
			want[u16(ft+4+2*k)] = true
		}
	}
	idx := make([]int, 0, len(want))
	for i := range want {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	nLook := u16(lookList)
	for _, li := range idx {
		if li >= nLook {
			continue
		}
		lk := lookList + u16(lookList+2+2*li)
		typ := u16(lk)
		for s, c := 0, u16(lk+4); s < c; s++ {
			st := lk + u16(lk+6+2*s)
			styp := typ
			if typ == 7 { // extension
				if u16(st) != 1 {
					continue
				}
				styp = u16(st + 2)
				st += int(be.Uint32(d[st+4:]))
			}
			if styp != 4 || u16(st) != 1 {
				continue
			}
			// Coverage: the first glyph of each ligature set.
			cov := st + u16(st+2)
			var firsts []int
			switch u16(cov) {
			case 1:
				for i, n := 0, u16(cov+2); i < n; i++ {
					firsts = append(firsts, u16(cov+4+2*i))
				}
			case 2:
				for i, n := 0, u16(cov+2); i < n; i++ {
					r := cov + 4 + 6*i
					for g := u16(r); g <= u16(r+2) && len(firsts) < 65536; g++ {
						firsts = append(firsts, g)
					}
				}
			}
			for i, n := 0, u16(st+4); i < n && i < len(firsts); i++ {
				set := st + u16(st+6+2*i)
				for k, c := 0, u16(set); k < c; k++ {
					lg := set + u16(set+2+2*k)
					out, comps := u16(lg), u16(lg+2)
					if comps < 2 || comps > 16 || out >= numGlyphs || firsts[i] >= numGlyphs {
						continue
					}
					l := ligature{first: uint16(firsts[i]), out: uint16(out)}
					ok := true
					for j := 0; j < comps-1; j++ {
						g := u16(lg + 4 + 2*j)
						ok = ok && g < numGlyphs
						l.rest = append(l.rest, uint16(g))
					}
					if ok && len(ligs) < maxLigatures {
						ligs = append(ligs, l)
					}
				}
			}
		}
	}
	return ligs
}

// writeLigatures writes a GSUB table holding one 'liga' feature with one
// ligature lookup. longest is the largest number of glyphs one rule reads.
func writeLigatures(ligs []ligature) (table []byte, longest int) {
	bySet := map[uint16][]ligature{}
	var firsts []uint16
	size := 0
	for _, l := range ligs {
		add := 4 + 2*len(l.rest) + 2
		if _, ok := bySet[l.first]; !ok {
			add += 6
		}
		if size+add > 58000 {
			break
		}
		size += add
		if _, ok := bySet[l.first]; !ok {
			firsts = append(firsts, l.first)
		}
		bySet[l.first] = append(bySet[l.first], l)
		longest = max(longest, len(l.rest)+1)
	}
	sort.Slice(firsts, func(i, j int) bool { return firsts[i] < firsts[j] })

	// Ligature substitution subtable.
	var sets bytes.Buffer
	setOff := make([]int, len(firsts))
	headLen := 6 + 2*len(firsts)
	for i, f := range firsts {
		setOff[i] = headLen + sets.Len()
		ls := bySet[f]
		var body bytes.Buffer
		binary.Write(&sets, be, uint16(len(ls)))
		base := 2 + 2*len(ls)
		for _, l := range ls {
			binary.Write(&sets, be, uint16(base+body.Len()))
			binary.Write(&body, be, []uint16{l.out, uint16(len(l.rest) + 1)})
			binary.Write(&body, be, l.rest)
		}
		sets.Write(body.Bytes())
	}
	var sub bytes.Buffer
	binary.Write(&sub, be, []uint16{1, uint16(headLen + sets.Len()), uint16(len(firsts))})
	for _, o := range setOff {
		binary.Write(&sub, be, uint16(o))
	}
	sub.Write(sets.Bytes())
	binary.Write(&sub, be, []uint16{1, uint16(len(firsts))})
	binary.Write(&sub, be, firsts)

	scripts := []string{"DFLT", "cyrl", "grek", "latn"}
	var w bytes.Buffer
	scriptList := 10
	scriptTable := 2 + 6*len(scripts) // offset inside the script list
	scriptListLen := scriptTable + 4 + 8
	featureList := scriptList + scriptListLen
	lookupList := featureList + 2 + 6 + 6
	binary.Write(&w, be, []uint16{1, 0, uint16(scriptList), uint16(featureList), uint16(lookupList)})
	binary.Write(&w, be, uint16(len(scripts)))
	for _, s := range scripts {
		w.WriteString(s)
		binary.Write(&w, be, uint16(scriptTable))
	}
	binary.Write(&w, be, []uint16{4, 0})            // script: default language system, no others
	binary.Write(&w, be, []uint16{0, 0xFFFF, 1, 0}) // language system: feature 0
	binary.Write(&w, be, uint16(1))                 // feature list
	w.WriteString("liga")
	binary.Write(&w, be, uint16(8))
	binary.Write(&w, be, []uint16{0, 1, 0})    // feature: lookup 0
	binary.Write(&w, be, []uint16{1, 4})       // lookup list: one lookup at 4
	binary.Write(&w, be, []uint16{4, 0, 1, 8}) // lookup: type 4, one subtable at 8
	w.Write(sub.Bytes())
	return w.Bytes(), longest
}
