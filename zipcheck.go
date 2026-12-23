package main

import (
	"encoding/binary"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

// Limits that separate a book from a decompression bomb.
const (
	maxEntries       = 20000
	maxEntrySize     = 256 << 20 // one file inside a book
	maxTotalSize     = 1 << 30   // all files inside a book
	maxRatioSize     = 32 << 20  // ratio only matters above this size
	maxRatio         = 150
	maxArchiveOnDisk = 1 << 30
)

type zEntry struct {
	Name     string
	Method   uint16
	Flags    uint16
	CRC      uint32
	CSize    uint64
	USize    uint64
	HdrOff   uint64
	ExtAttr  uint32
	Creator  uint16
	localEnd uint64
}

func (e *zEntry) isDir() bool { return strings.HasSuffix(e.Name, "/") }

// checkZip reads the archive's own structures directly, without trusting a
// ZIP library's interpretation, and reports anything a well-formed book
// archive would not contain. isZip is false when the data is not a ZIP
// archive at all.
func checkZip(data []byte) (entries []zEntry, problems []string, isZip bool) {
	defer func() {
		if r := recover(); r != nil {
			problems = append(problems, "archive structure is malformed")
		}
	}()
	le := binary.LittleEndian
	n := uint64(len(data))
	if n < 22 {
		return nil, nil, false
	}
	// End-of-central-directory record: search backwards.
	eocd := -1
	trailing := false
	lo := len(data) - 22 - 65535
	if lo < 0 {
		lo = 0
	}
	for i := len(data) - 22; i >= lo; i-- {
		if le.Uint32(data[i:]) == 0x06054b50 {
			clen := int(le.Uint16(data[i+20:]))
			if i+22+clen == len(data) {
				eocd, trailing = i, false
				break
			}
			if eocd < 0 {
				eocd, trailing = i, true
			}
		}
	}
	if eocd < 0 {
		return nil, nil, false
	}
	isZip = true
	add := func(format string, a ...any) { problems = append(problems, fmt.Sprintf(format, a...)) }
	if trailing {
		add("data hidden after the end of the archive")
	}
	if le.Uint32(data[0:]) != 0x04034b50 && le.Uint32(data[0:]) != 0x06054b50 {
		add("data hidden before the start of the archive")
	}
	if le.Uint16(data[eocd+4:]) != 0 || le.Uint16(data[eocd+6:]) != 0 {
		add("multi-disk archive")
	}
	count := uint64(le.Uint16(data[eocd+10:]))
	cdSize := uint64(le.Uint32(data[eocd+12:]))
	cdOff := uint64(le.Uint32(data[eocd+16:]))
	cdEndExpected := uint64(eocd)
	if count == 0xffff || cdSize == 0xffffffff || cdOff == 0xffffffff {
		// ZIP64: locator sits immediately before the EOCD record.
		if eocd < 20 || le.Uint32(data[eocd-20:]) != 0x07064b50 {
			add("archive directory is inconsistent")
			return nil, problems, true
		}
		z := le.Uint64(data[eocd-12:])
		if z+56 > n || le.Uint32(data[z:]) != 0x06064b50 {
			add("archive directory is inconsistent")
			return nil, problems, true
		}
		count = le.Uint64(data[z+32:])
		cdSize = le.Uint64(data[z+40:])
		cdOff = le.Uint64(data[z+48:])
		cdEndExpected = z
	}
	if count > maxEntries {
		add("archive holds %d entries, more than any book needs", count)
		return nil, problems, true
	}
	if cdOff > n || cdSize > n || cdOff+cdSize > n {
		add("archive directory points outside the file")
		return nil, problems, true
	}
	if cdOff+cdSize != cdEndExpected {
		add("data hidden around the archive directory")
	}
	p := cdOff
	seen := map[string]bool{}
	var total uint64
	for i := uint64(0); i < count; i++ {
		if p+46 > n || le.Uint32(data[p:]) != 0x02014b50 {
			add("archive directory is truncated")
			return entries, problems, true
		}
		e := zEntry{
			Creator: le.Uint16(data[p+4:]),
			Flags:   le.Uint16(data[p+8:]),
			Method:  le.Uint16(data[p+10:]),
			CRC:     le.Uint32(data[p+16:]),
			CSize:   uint64(le.Uint32(data[p+20:])),
			USize:   uint64(le.Uint32(data[p+24:])),
			ExtAttr: le.Uint32(data[p+38:]),
			HdrOff:  uint64(le.Uint32(data[p+42:])),
		}
		nl, el, cl := uint64(le.Uint16(data[p+28:])), uint64(le.Uint16(data[p+30:])), uint64(le.Uint16(data[p+32:]))
		if p+46+nl+el+cl > n {
			add("archive directory is truncated")
			return entries, problems, true
		}
		e.Name = string(data[p+46 : p+46+nl])
		extra := data[p+46+nl : p+46+nl+el]
		for len(extra) >= 4 { // ZIP64 extended information
			id, sz := le.Uint16(extra), int(le.Uint16(extra[2:]))
			if 4+sz > len(extra) {
				break
			}
			if id == 1 {
				f := extra[4 : 4+sz]
				take := func(cur *uint64, marker uint64) {
					if *cur == marker && len(f) >= 8 {
						*cur = le.Uint64(f)
						f = f[8:]
					}
				}
				take(&e.USize, 0xffffffff)
				take(&e.CSize, 0xffffffff)
				take(&e.HdrOff, 0xffffffff)
			}
			extra = extra[4+sz:]
		}
		p += 46 + nl + el + cl

		// Names.
		switch {
		case e.Name == "":
			add("entry with an empty name")
		case !utf8.ValidString(e.Name):
			add("entry name is not valid text")
		case seen[e.Name]:
			add("duplicate entry name %q", clip(e.Name))
		case strings.HasPrefix(e.Name, "/") || strings.Contains(e.Name, "\\") || (len(e.Name) > 1 && e.Name[1] == ':'):
			add("absolute or Windows-style path %q", clip(e.Name))
		default:
			for _, seg := range strings.Split(e.Name, "/") {
				if seg == ".." {
					add("path climbs out of the archive: %q", clip(e.Name))
					break
				}
			}
			for _, r := range e.Name {
				if r < 0x20 || r == 0x7f || r == 0x202e || r == 0x202d || r == 0x2066 || r == 0x2067 {
					add("entry name contains control characters")
					break
				}
			}
		}
		seen[e.Name] = true
		if e.Creator>>8 == 3 && (e.ExtAttr>>16)&0170000 == 0120000 {
			add("symbolic link %q", clip(e.Name))
		}
		if e.Flags&1 != 0 || e.Flags&0x40 != 0 {
			add("encrypted entry %q", clip(e.Name))
		}
		if e.Method != 0 && e.Method != 8 {
			add("non-standard compression in %q", clip(e.Name))
		}
		if e.USize > maxEntrySize {
			add("oversized entry %q", clip(e.Name))
		}
		if e.USize > maxRatioSize && e.CSize > 0 && e.USize/e.CSize > maxRatio {
			add("decompression bomb suspected in %q", clip(e.Name))
		}
		if e.Method == 0 && e.CSize != e.USize {
			add("stored entry %q declares two different sizes", clip(e.Name))
		}
		total += e.USize
		// Local header must agree with the directory.
		h := e.HdrOff
		if h+30 > n || le.Uint32(data[h:]) != 0x04034b50 {
			add("entry %q does not point at a file header", clip(e.Name))
			entries = append(entries, e)
			continue
		}
		lnl, lel := uint64(le.Uint16(data[h+26:])), uint64(le.Uint16(data[h+28:]))
		if h+30+lnl+lel > n {
			add("entry %q is truncated", clip(e.Name))
			entries = append(entries, e)
			continue
		}
		lname := string(data[h+30 : h+30+lnl])
		lflags, lmethod := le.Uint16(data[h+6:]), le.Uint16(data[h+8:])
		if lname != e.Name || lmethod != e.Method || (lflags&1) != (e.Flags&1) {
			add("the archive's two file listings disagree about %q", clip(e.Name))
		}
		if lflags&8 == 0 && e.Flags&8 == 0 {
			lcrc := le.Uint32(data[h+14:])
			lcs, lus := uint64(le.Uint32(data[h+18:])), uint64(le.Uint32(data[h+22:]))
			if lcrc != e.CRC || (lcs != 0xffffffff && lcs != e.CSize) || (lus != 0xffffffff && lus != e.USize) {
				add("the archive's two file listings disagree about %q", clip(e.Name))
			}
		}
		e.localEnd = h + 30 + lnl + lel + e.CSize
		if e.localEnd > n {
			add("entry %q runs past the end of the file", clip(e.Name))
		}
		entries = append(entries, e)
	}
	if total > maxTotalSize {
		add("contents expand to more than %d MiB", maxTotalSize>>20)
	}
	// Layout: entries must tile the space before the directory, leaving
	// room only for optional data descriptors.
	order := make([]*zEntry, 0, len(entries))
	for i := range entries {
		if entries[i].localEnd != 0 {
			order = append(order, &entries[i])
		}
	}
	sort.Slice(order, func(i, j int) bool { return order[i].HdrOff < order[j].HdrOff })
	gapOK := func(prev *zEntry, gap uint64) bool {
		if gap == 0 {
			return true
		}
		return prev != nil && prev.Flags&8 != 0 && (gap == 12 || gap == 16 || gap == 20 || gap == 24)
	}
	var prev *zEntry
	pos := uint64(0)
	for _, e := range order {
		if e.HdrOff < pos {
			add("entries overlap inside the archive")
			break
		}
		if !gapOK(prev, e.HdrOff-pos) {
			add("data hidden between entries of the archive")
			break
		}
		pos, prev = e.localEnd, e
	}
	if len(order) > 0 && cdOff >= pos && !gapOK(prev, cdOff-pos) {
		add("data hidden between entries of the archive")
	}
	if len(order) > 0 && cdOff < pos {
		add("entries overlap the archive directory")
	}
	return entries, dedupe(problems), true
}

// trimZeroPadding removes a short run of zero bytes after the end of the
// archive. Some packaging tools leave such padding; zeros carry no payload.
func trimZeroPadding(data []byte) []byte {
	const maxPad = 4096
	lo := len(data) - 22 - maxPad
	if lo < 0 {
		lo = 0
	}
	for i := len(data) - 22; i >= lo; i-- {
		if binary.LittleEndian.Uint32(data[i:]) != 0x06054b50 {
			continue
		}
		end := i + 22 + int(binary.LittleEndian.Uint16(data[i+20:]))
		if end >= len(data) {
			return data
		}
		for _, c := range data[end:] {
			if c != 0 {
				return data
			}
		}
		return data[:end]
	}
	return data
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// clip shortens and neutralises untrusted text for display.
func clip(s string) string {
	s = safeText(s)
	if len(s) > 80 {
		s = s[:77] + "..."
	}
	return s
}

// safeText removes control and escape characters so that text taken from a
// book cannot drive the terminal.
func safeText(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\t' || r == '\n':
			b.WriteByte(' ')
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0):
		case r == 0x202a || r == 0x202b || r == 0x202c || r == 0x202d || r == 0x202e ||
			r == 0x2066 || r == 0x2067 || r == 0x2068 || r == 0x2069 || r == 0xfeff || r == utf8.RuneError:
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
