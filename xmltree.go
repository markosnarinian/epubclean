package main

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"strings"
	"unicode/utf16"

	"golang.org/x/net/html"
	"golang.org/x/net/html/charset"
)

const (
	nsXHTML = "http://www.w3.org/1999/xhtml"
	nsSVG   = "http://www.w3.org/2000/svg"
	nsMath  = "http://www.w3.org/1998/Math/MathML"
	nsEPUB  = "http://www.idpf.org/2007/ops"
	nsXLink = "http://www.w3.org/1999/xlink"
	nsXML   = "http://www.w3.org/XML/1998/namespace"
	nsOPF   = "http://www.idpf.org/2007/opf"
	nsDC    = "http://purl.org/dc/elements/1.1/"
	nsNCX   = "http://www.daisy.org/z3986/2005/ncx/"
	nsCont  = "urn:oasis:names:tc:opendocument:xmlns:container"
	nsEnc   = "http://www.w3.org/2001/04/xmlenc#"
)

const (
	maxXMLDepth = 400
	maxXMLNodes = 3_000_000
)

type Attr struct{ NS, Name, Val string }

// Node is an element (Name != "") or a text node.
type Node struct {
	NS, Name string
	Attrs    []Attr
	Kids     []*Node
	Text     string
}

func (n *Node) isText() bool { return n.Name == "" }

func (n *Node) attr(ns, name string) (string, bool) {
	for _, a := range n.Attrs {
		if a.NS == ns && a.Name == name {
			return a.Val, true
		}
	}
	return "", false
}

func (n *Node) get(name string) string { v, _ := n.attr("", name); return v }

// child returns the first child element with the given local name.
func (n *Node) child(name string) *Node {
	for _, k := range n.Kids {
		if k.Name == name {
			return k
		}
	}
	return nil
}

func (n *Node) children(name string) []*Node {
	var out []*Node
	for _, k := range n.Kids {
		if k.Name == name {
			out = append(out, k)
		}
	}
	return out
}

// walk visits every element below n, depth first.
func (n *Node) walk(f func(*Node)) {
	for _, k := range n.Kids {
		if !k.isText() {
			f(k)
			k.walk(f)
		}
	}
}

func (n *Node) textContent() string {
	var b strings.Builder
	var rec func(*Node)
	rec = func(x *Node) {
		if x.isText() {
			b.WriteString(x.Text)
			return
		}
		for _, k := range x.Kids {
			rec(k)
		}
	}
	rec(n)
	return b.String()
}

// toUTF8 converts UTF-16 input (recognised by its byte order mark) and
// strips a UTF-8 byte order mark.
func toUTF8(data []byte) (out []byte, converted bool) {
	if len(data) >= 3 && data[0] == 0xef && data[1] == 0xbb && data[2] == 0xbf {
		return data[3:], false
	}
	if len(data) >= 2 && ((data[0] == 0xff && data[1] == 0xfe) || (data[0] == 0xfe && data[1] == 0xff)) {
		big := data[0] == 0xfe
		body := data[2:]
		u := make([]uint16, 0, len(body)/2)
		for i := 0; i+1 < len(body); i += 2 {
			if big {
				u = append(u, uint16(body[i])<<8|uint16(body[i+1]))
			} else {
				u = append(u, uint16(body[i+1])<<8|uint16(body[i]))
			}
		}
		return []byte(string(utf16.Decode(u))), true
	}
	return data, false
}

// parseXML parses a document strictly. Document type definitions are never
// processed, so external entities and entity expansion cannot occur; the
// named HTML entities are the only ones recognised.
func parseXML(data []byte) (*Node, error) {
	data, converted := toUTF8(data)
	d := xml.NewDecoder(bytes.NewReader(data))
	d.Strict = true
	d.Entity = xml.HTMLEntity
	d.CharsetReader = func(label string, in io.Reader) (io.Reader, error) {
		if converted {
			return in, nil
		}
		return charset.NewReaderLabel(label, in)
	}
	root := &Node{Name: "#root"}
	stack := []*Node{root}
	nodes := 0
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		nodes++
		if nodes > maxXMLNodes {
			return nil, errors.New("document is too large")
		}
		cur := stack[len(stack)-1]
		switch t := tok.(type) {
		case xml.StartElement:
			if len(stack) > maxXMLDepth {
				return nil, errors.New("document is nested too deeply")
			}
			n := &Node{NS: t.Name.Space, Name: t.Name.Local}
			for _, a := range t.Attr {
				if a.Name.Space == "xmlns" || (a.Name.Space == "" && a.Name.Local == "xmlns") {
					continue
				}
				n.Attrs = append(n.Attrs, Attr{a.Name.Space, a.Name.Local, a.Value})
			}
			cur.Kids = append(cur.Kids, n)
			stack = append(stack, n)
		case xml.EndElement:
			if len(stack) > 1 {
				stack = stack[:len(stack)-1]
			}
		case xml.CharData:
			if len(stack) > 1 {
				cur.Kids = append(cur.Kids, &Node{Text: string(t)})
			}
		}
	}
	for _, k := range root.Kids {
		if !k.isText() {
			return k, nil
		}
	}
	return nil, errors.New("document has no root element")
}

// parseHTML is the lenient fallback for chapters that are not well-formed
// XML. It uses an HTML5 parser, which never fails.
func parseHTML(data []byte) (*Node, error) {
	data, converted := toUTF8(data)
	var r io.Reader = bytes.NewReader(data)
	if !converted {
		if cr, err := charset.NewReader(r, "text/html"); err == nil {
			r = cr
		}
	}
	doc, err := html.Parse(r)
	if err != nil {
		return nil, err
	}
	nodes := 0
	var conv func(h *html.Node, depth int) *Node
	conv = func(h *html.Node, depth int) *Node {
		nodes++
		if nodes > maxXMLNodes || depth > maxXMLDepth {
			return nil
		}
		switch h.Type {
		case html.TextNode:
			return &Node{Text: h.Data}
		case html.ElementNode:
			n := &Node{Name: h.Data, NS: nsXHTML}
			switch h.Namespace {
			case "svg":
				n.NS = nsSVG
			case "math":
				n.NS = nsMath
			}
			for _, a := range h.Attr {
				ns := ""
				switch a.Namespace {
				case "xlink":
					ns = nsXLink
				case "xml":
					ns = nsXML
				case "":
					if strings.HasPrefix(a.Key, "xmlns") {
						continue
					}
					if strings.HasPrefix(a.Key, "epub:") {
						n.Attrs = append(n.Attrs, Attr{nsEPUB, a.Key[5:], a.Val})
						continue
					}
				default:
					continue
				}
				n.Attrs = append(n.Attrs, Attr{ns, a.Key, a.Val})
			}
			for c := h.FirstChild; c != nil; c = c.NextSibling {
				if k := conv(c, depth+1); k != nil {
					n.Kids = append(n.Kids, k)
				}
			}
			return n
		}
		return nil
	}
	for c := doc.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode {
			if n := conv(c, 0); n != nil {
				return n, nil
			}
		}
	}
	return nil, errors.New("document has no root element")
}

var voidElems = map[string]bool{
	"area": true, "br": true, "col": true, "hr": true, "img": true, "link": true,
	"meta": true, "wbr": true,
}

var nsPrefix = map[string]string{nsXML: "xml", nsEPUB: "epub", nsXLink: "xlink", nsOPF: "opf", nsDC: "dc"}

func escText(b *strings.Builder, s string, attr bool) {
	for _, r := range s {
		switch {
		case r == '&':
			b.WriteString("&amp;")
		case r == '<':
			b.WriteString("&lt;")
		case r == '>':
			b.WriteString("&gt;")
		case r == '"' && attr:
			b.WriteString("&quot;")
		case attr && (r == '\n' || r == '\t' || r == '\r'):
			b.WriteString("&#32;")
		case r == '\r':
		case r == '\t' || r == '\n':
			b.WriteRune(r)
		case r < 0x20 || r == 0xfffe || r == 0xffff:
		default:
			b.WriteRune(r)
		}
	}
}

// serialize writes a tree as XML. Every byte of the output is generated
// here; nothing is copied from the source document's markup.
func serialize(root *Node, prolog string, extraNS map[string]string) []byte {
	var b strings.Builder
	b.WriteString(prolog)
	var rec func(n *Node, parentNS string, top bool)
	rec = func(n *Node, parentNS string, top bool) {
		if n.isText() {
			escText(&b, n.Text, false)
			return
		}
		b.WriteByte('<')
		b.WriteString(n.Name)
		if n.NS != parentNS && n.NS != "" {
			b.WriteString(` xmlns="`)
			escText(&b, n.NS, true)
			b.WriteByte('"')
			if n.NS == nsSVG {
				b.WriteString(` xmlns:xlink="` + nsXLink + `"`)
			}
		}
		if top {
			for _, p := range sortedKeys(extraNS) {
				b.WriteString(` xmlns:` + p + `="` + extraNS[p] + `"`)
			}
		}
		for _, a := range n.Attrs {
			b.WriteByte(' ')
			if a.NS != "" {
				b.WriteString(nsPrefix[a.NS] + ":")
			}
			b.WriteString(a.Name)
			b.WriteString(`="`)
			escText(&b, a.Val, true)
			b.WriteByte('"')
		}
		if len(n.Kids) == 0 && (n.NS != nsXHTML || voidElems[n.Name]) {
			b.WriteString("/>")
			return
		}
		b.WriteByte('>')
		for _, k := range n.Kids {
			rec(k, n.NS, false)
		}
		b.WriteString("</" + n.Name + ">")
	}
	rec(root, "", true)
	b.WriteByte('\n')
	return []byte(b.String())
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}
