package main

import (
	"bytes"
	"unicode/utf8"
)

// sniff identifies a file by its leading bytes. The file name and any
// declared type are never consulted. It returns "" when nothing matches.
func sniff(b []byte) string {
	has := func(off int, sig string) bool {
		return len(b) >= off+len(sig) && string(b[off:off+len(sig)]) == sig
	}
	switch {
	case has(0, "\xff\xd8\xff"):
		return "jpeg"
	case has(0, "\x89PNG\r\n\x1a\n"):
		return "png"
	case has(0, "GIF87a"), has(0, "GIF89a"):
		return "gif"
	case has(0, "RIFF") && has(8, "WEBP"):
		return "webp"
	case has(0, "BM") && len(b) > 14 && b[6] == 0 && b[7] == 0 && b[8] == 0 && b[9] == 0:
		return "bmp"
	case has(0, "II*\x00"), has(0, "MM\x00*"):
		return "tiff"
	case has(0, "\x00\x01\x00\x00"), has(0, "OTTO"), has(0, "true"):
		return "sfnt"
	case has(0, "ttcf"):
		return "ttc"
	case has(0, "wOFF"):
		return "woff"
	case has(0, "wOF2"):
		return "woff2"
	case has(0, "%PDF"):
		return "pdf"
	case has(0, "PK\x03\x04"), has(0, "PK\x05\x06"), has(0, "PK\x07\x08"):
		return "zip"
	case has(0, "MZ"):
		return "pe"
	case has(0, "\x7fELF"):
		return "elf"
	case has(0, "\xfe\xed\xfa\xce"), has(0, "\xfe\xed\xfa\xcf"), has(0, "\xce\xfa\xed\xfe"),
		has(0, "\xcf\xfa\xed\xfe"), has(0, "\xca\xfe\xba\xbe"), has(0, "\xbe\xba\xfe\xca"):
		return "macho"
	case has(0, "Rar!\x1a\x07"):
		return "rar"
	case has(0, "7z\xbc\xaf\x27\x1c"):
		return "7z"
	case has(0, "\x1f\x8b"):
		return "gzip"
	case has(0, "\xd0\xcf\x11\xe0\xa1\xb1\x1a\xe1"):
		return "ole"
	case has(0, "#!"):
		return "script"
	case has(0, "L\x00\x00\x00\x01\x14\x02\x00"):
		return "lnk"
	case has(0, "ID3"), has(0, "\xff\xfb"), has(0, "\xff\xf3"), has(0, "fLaC"), has(0, "OggS"):
		return "audio"
	case has(4, "ftyp"), has(0, "\x1a\x45\xdf\xa3"):
		return "video"
	case has(0, "BOOKMOBI"), has(60, "BOOKMOBI"), has(60, "TEXtREAd"):
		return "mobi"
	case has(0, "AT&TFORM"):
		return "djvu"
	case has(0, "ITSF"):
		return "chm"
	case has(0, "{\\rtf"):
		return "rtf"
	}
	return ""
}

var kindNames = map[string]string{
	"jpeg": "JPEG image", "png": "PNG image", "gif": "GIF image", "webp": "WebP image",
	"bmp": "BMP image", "tiff": "TIFF image", "sfnt": "font", "ttc": "font collection",
	"woff": "WOFF font", "woff2": "WOFF2 font", "pdf": "PDF document", "zip": "ZIP archive",
	"pe": "Windows executable", "elf": "Linux executable", "macho": "macOS executable",
	"rar": "RAR archive", "7z": "7-Zip archive", "gzip": "gzip archive",
	"ole": "legacy Office document", "script": "shell script", "lnk": "Windows shortcut",
	"audio": "audio file", "video": "video file", "mobi": "Kindle book", "djvu": "DjVu document",
	"chm": "compiled help file", "rtf": "RTF document", "text": "text file",
	"markup": "XML or HTML file", "": "unknown data",
}

func kindName(k string) string {
	if n, ok := kindNames[k]; ok {
		return n
	}
	return k
}

// dangerousKinds are content types that have no business inside a book.
var dangerousKinds = map[string]bool{
	"pe": true, "elf": true, "macho": true, "script": true, "lnk": true, "pdf": true,
	"zip": true, "rar": true, "7z": true, "gzip": true, "ole": true, "chm": true, "rtf": true,
}

// looksLikeText reports whether b is plausibly text: valid UTF-8 (or UTF-16
// with a byte order mark) without NUL bytes.
func looksLikeText(b []byte) bool {
	if len(b) >= 2 && ((b[0] == 0xff && b[1] == 0xfe) || (b[0] == 0xfe && b[1] == 0xff)) {
		return true
	}
	head := b
	if len(head) > 8192 {
		head = head[:8192]
	}
	if bytes.IndexByte(head, 0) >= 0 {
		return false
	}
	if !utf8.Valid(head) {
		// Tolerate a multi-byte character cut at the 8 KiB boundary and
		// legacy 8-bit encodings: require mostly printable bytes instead.
		ctl := 0
		for _, c := range head {
			if c < 0x09 || (c > 0x0d && c < 0x20) {
				ctl++
			}
		}
		return ctl == 0
	}
	return true
}

// describeLoose names the type of a file found outside a book.
func describeLoose(b []byte) string {
	if k := sniff(b); k != "" {
		return kindName(k)
	}
	t := bytes.TrimLeft(b, "\xef\xbb\xbf \t\r\n")
	if len(t) > 0 && t[0] == '<' && looksLikeText(b) {
		return kindName("markup")
	}
	if len(b) > 0 && looksLikeText(b) {
		return kindName("text")
	}
	return kindName("")
}
