package webfetch

import (
	"fmt"
	"net/url"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// render 把 HTML 文档转成 Markdown。标题取 <title>，没有就取第一个 <h1>。正文取 <main>；没有
// 时取唯一的 <article>；再没有取 <body>——取 <body> 时页面级的页眉、导航、页脚与侧栏不算正文。
// 脚本、样式、表单、嵌入物与隐藏的元素一概不要。链接改写成完整地址，读的人可以接着打开。
func render(doc *html.Node, base *url.URL) (title, text string) {
	title = oneLine(textOf(find(doc, atom.Title)))
	if title == "" {
		title = oneLine(textOf(find(doc, atom.H1)))
	}
	root, scoped := contentRoot(doc)
	w := &mdWriter{base: base, keepHeader: scoped}
	w.children(root)
	return title, tidy(w.b.String())
}

// contentRoot 选正文的根；scoped 表示选中的是 <main> / <article>（其中的 <header> 属于正文）。
func contentRoot(doc *html.Node) (root *html.Node, scoped bool) {
	if m := find(doc, atom.Main); m != nil {
		return m, true
	}
	if articles := findAll(doc, atom.Article); len(articles) == 1 {
		return articles[0], true
	}
	if b := find(doc, atom.Body); b != nil {
		return b, false
	}
	return doc, false
}

type listState struct {
	ordered bool
	n       int
}

// mdWriter 边遍历边写 Markdown。块之间的空行、行尾空白在 tidy 里统一收拾。
type mdWriter struct {
	b          strings.Builder
	base       *url.URL
	pre        int // 在 <pre> 里的层数：里面的空白原样保留
	lists      []listState
	keepHeader bool
}

func (w *mdWriter) sub() *mdWriter {
	return &mdWriter{base: w.base, pre: w.pre, lists: w.lists, keepHeader: w.keepHeader}
}

func (w *mdWriter) lastByte() byte {
	s := w.b.String()
	if s == "" {
		return '\n'
	}
	return s[len(s)-1]
}

func (w *mdWriter) block()   { w.b.WriteString("\n\n") }
func (w *mdWriter) newline() { w.b.WriteString("\n") }

// text 写一段文本：<pre> 外把连续空白折成一个空格，行首与已有空白之后不再补空格。
func (w *mdWriter) text(s string) {
	if w.pre > 0 {
		w.b.WriteString(s)
		return
	}
	collapsed := strings.Join(strings.Fields(s), " ")
	lead := len(s) > 0 && isSpace(s[0])
	trail := len(s) > 0 && isSpace(s[len(s)-1])
	if collapsed == "" {
		if lead && !isSpace(w.lastByte()) && w.lastByte() != '\n' {
			w.b.WriteByte(' ')
		}
		return
	}
	if lead && !isSpace(w.lastByte()) && w.lastByte() != '\n' {
		w.b.WriteByte(' ')
	}
	w.b.WriteString(collapsed)
	if trail {
		w.b.WriteByte(' ')
	}
}

func (w *mdWriter) children(n *html.Node) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		w.node(c)
	}
}

// inline 把 n 的内容写成一行文本（链接文字、标题、表格单元格用）。
func (w *mdWriter) inline(n *html.Node) string {
	s := w.sub()
	s.children(n)
	return oneLine(s.b.String())
}

func (w *mdWriter) node(n *html.Node) {
	switch n.Type {
	case html.TextNode:
		w.text(n.Data)
		return
	case html.ElementNode:
	default:
		return
	}
	if w.skip(n) {
		return
	}
	switch n.DataAtom {
	case atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6:
		level := int(n.Data[1] - '0')
		if t := w.inline(n); t != "" {
			w.block()
			w.b.WriteString(strings.Repeat("#", level) + " " + t)
			w.block()
		}
	case atom.P, atom.Div, atom.Section, atom.Article, atom.Main, atom.Header, atom.Figure,
		atom.Figcaption, atom.Address, atom.Details, atom.Summary, atom.Center:
		w.block()
		w.children(n)
		w.block()
	case atom.Br:
		w.newline()
	case atom.Hr:
		w.block()
		w.b.WriteString("---")
		w.block()
	case atom.Pre:
		w.block()
		w.b.WriteString("```\n")
		w.pre++
		w.children(n)
		w.pre--
		if w.lastByte() != '\n' {
			w.newline()
		}
		w.b.WriteString("```")
		w.block()
	case atom.Code, atom.Kbd, atom.Samp:
		if w.pre > 0 {
			w.children(n)
			return
		}
		if t := w.inline(n); t != "" {
			w.b.WriteString("`" + t + "`")
		}
	case atom.Blockquote:
		s := w.sub()
		s.children(n)
		quoted := tidy(s.b.String())
		if quoted == "" {
			return
		}
		w.block()
		for _, line := range strings.Split(quoted, "\n") {
			w.b.WriteString(strings.TrimRight("> "+line, " ") + "\n")
		}
		w.block()
	case atom.Ul, atom.Ol:
		// 嵌在列表项里的列表紧跟着那一项，不另起段落
		nested := len(w.lists) > 0
		if nested {
			w.newline()
		} else {
			w.block()
		}
		w.lists = append(w.lists, listState{ordered: n.DataAtom == atom.Ol})
		w.children(n)
		w.lists = w.lists[:len(w.lists)-1]
		if !nested {
			w.block()
		}
	case atom.Li:
		w.listItem(n)
	case atom.Dt:
		w.block()
		w.children(n)
		w.newline()
	case atom.Dd:
		w.newline()
		w.b.WriteString(": ")
		w.children(n)
		w.newline()
	case atom.A:
		w.link(n)
	case atom.Img:
		if alt := oneLine(attr(n, "alt")); alt != "" {
			w.b.WriteString("![" + alt + "]")
		}
	case atom.Table:
		w.table(n)
	default:
		w.children(n)
	}
}

func (w *mdWriter) listItem(n *html.Node) {
	if len(w.lists) == 0 { // 游离的 <li> 按无序列表写
		w.lists = append(w.lists, listState{})
		defer func() { w.lists = w.lists[:len(w.lists)-1] }()
	}
	top := &w.lists[len(w.lists)-1]
	top.n++
	marker := "- "
	if top.ordered {
		marker = fmt.Sprintf("%d. ", top.n)
	}
	if w.lastByte() != '\n' {
		w.newline()
	}
	w.b.WriteString(strings.Repeat("  ", len(w.lists)-1) + marker)
	w.children(n)
	w.newline()
}

func (w *mdWriter) link(n *html.Node) {
	label := w.inline(n)
	href := strings.TrimSpace(attr(n, "href"))
	if href == "" || strings.HasPrefix(href, "#") {
		w.text(label)
		return
	}
	ref, err := url.Parse(href)
	if err != nil {
		w.text(label)
		return
	}
	abs := w.base.ResolveReference(ref)
	if abs.Scheme != "http" && abs.Scheme != "https" { // javascript:、mailto: 之类只留文字
		w.text(label)
		return
	}
	if label == "" { // 只有图标的链接没有可读的文字
		return
	}
	if label == abs.String() {
		w.b.WriteString(label)
	} else {
		w.b.WriteString("[" + label + "](" + abs.String() + ")")
	}
}

func (w *mdWriter) table(n *html.Node) {
	var rows [][]string
	var walk func(*html.Node)
	walk = func(x *html.Node) {
		for c := x.FirstChild; c != nil; c = c.NextSibling {
			if c.Type != html.ElementNode || w.skip(c) {
				continue
			}
			switch c.DataAtom {
			case atom.Tr:
				var cells []string
				for td := c.FirstChild; td != nil; td = td.NextSibling {
					if td.Type == html.ElementNode && (td.DataAtom == atom.Td || td.DataAtom == atom.Th) {
						cells = append(cells, strings.ReplaceAll(w.inline(td), "|", `\|`))
					}
				}
				if len(cells) > 0 {
					rows = append(rows, cells)
				}
			case atom.Table: // 嵌套的表格按它自己的行列出
			default:
				walk(c)
			}
		}
	}
	walk(n)
	if len(rows) == 0 {
		return
	}
	w.block()
	for i, row := range rows {
		w.b.WriteString("| " + strings.Join(row, " | ") + " |\n")
		if i == 0 {
			w.b.WriteString(strings.Repeat("| --- ", len(row)) + "|\n")
		}
	}
	w.block()
}

// skip 报告一个元素是否不算正文。
func (w *mdWriter) skip(n *html.Node) bool {
	switch n.DataAtom {
	case atom.Script, atom.Style, atom.Noscript, atom.Template, atom.Svg, atom.Math, atom.Canvas,
		atom.Iframe, atom.Object, atom.Embed, atom.Nav, atom.Aside, atom.Footer, atom.Form,
		atom.Button, atom.Select, atom.Input, atom.Textarea, atom.Dialog, atom.Head:
		return true
	case atom.Header:
		if !w.keepHeader {
			return true
		}
	}
	if hasAttr(n, "hidden") || strings.EqualFold(attr(n, "aria-hidden"), "true") {
		return true
	}
	style := strings.ToLower(strings.ReplaceAll(attr(n, "style"), " ", ""))
	return strings.Contains(style, "display:none") || strings.Contains(style, "visibility:hidden")
}

// tidy 收拾 Markdown：去掉行尾空白，连续的空行并成一个，首尾空白去掉；代码块里的空行原样保留。
func tidy(s string) string {
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	inFence, blank := false, false
	for _, line := range lines {
		line = strings.TrimRight(line, " \t\r")
		if strings.HasPrefix(line, "```") {
			inFence = !inFence
		}
		if line == "" && !inFence {
			if blank {
				continue
			}
			blank = true
		} else {
			blank = false
		}
		out = append(out, line)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func find(n *html.Node, a atom.Atom) *html.Node {
	if n.Type == html.ElementNode && n.DataAtom == a {
		return n
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if f := find(c, a); f != nil {
			return f
		}
	}
	return nil
}

func findAll(n *html.Node, a atom.Atom) []*html.Node {
	var out []*html.Node
	var walk func(*html.Node)
	walk = func(x *html.Node) {
		if x.Type == html.ElementNode && x.DataAtom == a {
			out = append(out, x)
			return
		}
		for c := x.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return out
}

func textOf(n *html.Node) string {
	if n == nil {
		return ""
	}
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(x *html.Node) {
		if x.Type == html.TextNode {
			b.WriteString(x.Data)
		}
		for c := x.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func hasAttr(n *html.Node, key string) bool {
	for _, a := range n.Attr {
		if a.Key == key {
			return true
		}
	}
	return false
}

func isSpace(b byte) bool { return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f' }

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
