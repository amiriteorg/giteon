package web

import (
	"bytes"
	"errors"
	"html/template"
	"regexp"
	"strconv"
	"strings"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extended "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	output "github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
	"golang.org/x/net/html"
)

// Whoever writes a text decides how much work it is to read it. So there is an end to everything that can repeat itself. Nobody writes that much.
const (
	longestProse = 256 << 10
	mostSigns    = 1000    // of one paragraph, that begin or end a link or something bold. Others are only text
	mostCells    = 50000   // of all tables together
	mostNotes    = 1000    // below a text
	mostPictures = 100     // on one page, each from another file. Others are links
	deepestText  = 100     // lists, quotations and notes in each other
	deepestPage  = 250     // elements in each other
	mostMade     = 2 << 20 // bytes of HTML
)

// prose is what somebody has written in Markdown, as a page can show it: only elements that cleaner knows, and in their attributes nothing but
// addresses that Giteon has looked at, sizes and words.
type prose struct {
	HTML   template.HTML
	Hidden int  // comments and other things that nobody sees on the page, but that an agent reads
	Unseen bool // it has characters that nobody would see
}

var errTooOdd = errors.New("too much work to show this as a page")

// markdown reads what people know from GitHub.
var markdown = parser.NewParser(
	parser.WithBlockParsers(
		util.Prioritized(parser.NewSetextHeadingParser(), 100),
		util.Prioritized(parser.NewThematicBreakParser(), 200),
		util.Prioritized(notDeep{parser.NewListParser()}, 300),
		util.Prioritized(parser.NewListItemParser(), 400),
		util.Prioritized(parser.NewCodeBlockParser(), 500),
		util.Prioritized(parser.NewATXHeadingParser(), 600),
		util.Prioritized(parser.NewFencedCodeBlockParser(), 700),
		util.Prioritized(notDeep{parser.NewBlockquoteParser()}, 800),
		util.Prioritized(parser.NewHTMLBlockParser(), 900),
		util.Prioritized(notDeep{countNotes{extension.NewFootnoteBlockParser()}}, 999),
		util.Prioritized(parser.NewParagraphParser(), 1000),
	),
	parser.WithParagraphTransformers(append(parser.DefaultParagraphTransformers(),
		util.Prioritized(smallTables{extension.NewTableParagraphTransformer()}, 200))...),
	parser.WithASTTransformers(util.Prioritized(extension.NewTableASTTransformer(), 0), util.Prioritized(extension.NewFootnoteASTTransformer(), 999)),
	parser.WithInlineParsers(
		util.Prioritized(extension.NewTaskCheckBoxParser(), 0),
		util.Prioritized(closedCode{parser.NewCodeSpanParser()}, 100),
		util.Prioritized(extension.NewFootnoteParser(), 101),
		util.Prioritized(fewSigns{parser.NewLinkParser()}, 200),
		util.Prioritized(parser.NewAutoLinkParser(), 300),
		util.Prioritized(parser.NewRawHTMLParser(), 400),
		util.Prioritized(fewSigns{parser.NewEmphasisParser()}, 500),
		util.Prioritized(fewSigns{extension.NewStrikethroughParser()}, 500),
		util.Prioritized(extension.NewLinkifyParser(), 999),
	),
)

// notDeep is for what can be in itself. What would be deeper is only text.
type notDeep struct{ parser.BlockParser }

func (d notDeep) Open(in ast.Node, reader text.Reader, pc parser.Context) (ast.Node, parser.State) {
	if len(pc.OpenedBlocks()) > deepestText {
		return nil, parser.NoChildren
	}
	return d.BlockParser.Open(in, reader, pc)
}

// fewSigns reads only so many signs in one paragraph.
type fewSigns struct{ parser.InlineParser }

var signs = parser.NewContextKey()

type counted struct {
	in ast.Node
	n  int
}

func (f fewSigns) Parse(in ast.Node, block text.Reader, pc parser.Context) ast.Node {
	c, _ := pc.Get(signs).(*counted)
	if c == nil || c.in != in {
		c = &counted{in: in}
		pc.Set(signs, c)
	}
	if c.n++; c.n > mostSigns {
		return nil
	}
	return f.InlineParser.Parse(in, block, pc)
}

func (f fewSigns) CloseBlock(in ast.Node, block text.Reader, pc parser.Context) {
	if p, ends := f.InlineParser.(parser.CloseBlocker); ends {
		p.CloseBlock(in, block, pc)
	}
}

// closedCode reads code in a line only if it has an end.
type closedCode struct{ parser.InlineParser }

var ends = parser.NewContextKey()

// endsOfCode says where the last group of so many signs is in a paragraph.
type endsOfCode struct {
	in   ast.Node
	last map[int]int
}

func (c closedCode) Parse(in ast.Node, block text.Reader, pc parser.Context) ast.Node {
	e, _ := pc.Get(ends).(*endsOfCode)
	if e == nil || e.in != in {
		e = &endsOfCode{in, map[int]int{}}
		for _, line := range in.Lines().Sliced(0, in.Lines().Len()) {
			for i, n := line.Start, 0; i < line.Stop; i += max(n, 1) {
				if n = signsAt(block.Source()[i:line.Stop]); n > 0 {
					e.last[n] = i
				}
			}
		}
		pc.Set(ends, e)
	}
	rest, at := block.PeekLine()
	if n := signsAt(rest); e.last[n] <= at.Start { // it is only text
		block.Advance(n)
		return ast.NewTextSegment(at.WithStop(at.Start + n))
	}
	return c.InlineParser.Parse(in, block, pc)
}

func signsAt(text []byte) int { return len(text) - len(bytes.TrimLeft(text, "`")) }

// countNotes counts the notes, because the library leaves out those that nobody refers to.
type countNotes struct{ parser.BlockParser }

var notes = parser.NewContextKey()

func (c countNotes) Open(in ast.Node, reader text.Reader, pc parser.Context) (ast.Node, parser.State) {
	n, _ := pc.Get(notes).(int)
	if n > mostNotes { // nobody gets this text as a page
		return nil, parser.NoChildren
	}
	note, state := c.BlockParser.Open(in, reader, pc)
	if note != nil {
		pc.Set(notes, n+1)
	}
	return note, state
}

// references counts the addresses that the library leaves out, because there is already one with the same name.
type references struct {
	parser.Context
	again int
}

func (a *references) AddReference(r parser.Reference) {
	if _, found := a.Reference(util.ToLinkReference(r.Label())); found {
		a.again++
	}
	a.Context.AddReference(r)
}

// smallTables leaves a table as it is written if it and those before it are too large together.
type smallTables struct{ parser.ParagraphTransformer }

var cells = parser.NewContextKey()

func (s smallTables) Transform(p *ast.Paragraph, reader text.Reader, pc parser.Context) {
	columns, ruled := 0, false
	for _, line := range p.Lines().Sliced(0, p.Lines().Len()) {
		text := line.Value(reader.Source())
		columns, ruled = max(columns, 1+bytes.Count(text, []byte("|"))), ruled || len(bytes.Trim(text, "|:- \t\r\n\f")) == 0
	}
	n, _ := pc.Get(cells).(int)
	if n += columns * p.Lines().Len(); ruled && n <= mostCells { // no table is without a line below its first row
		pc.Set(cells, n)
		s.ParagraphTransformer.Transform(p, reader, pc)
	}
}

// whereTo says where something leads that is written in a text, or nothing if it leads nowhere that Giteon can name.
type whereTo struct {
	link    func(to string) string
	picture func(to string) string // only if Giteon has it
	own     string                 // what anchors begin with, if there are several texts on a page
}

// settings are what some files begin with, for programs.
var settings = regexp.MustCompile(`^---[ \t]*\n((?:[A-Za-z_][\w -]*:.*\n)(?:.*\n)*?)(?:---|\.\.\.)[ \t]*(?:\n|$)`)

// reading has a place for each text that Giteon reads at the moment. A long one can need almost 40 MB for that. It is work for the processor
// alone, so more at once wouldn't be done sooner.
var reading = make(chan struct{}, 4)

func readProse(source string, to whereTo) (prose, error) {
	reading <- struct{}{}
	defer func() { <-reading }()
	source = strings.ReplaceAll(strings.TrimPrefix(source, "\ufeff"), "\r\n", "\n") // some editors on Windows begin a file with this
	if strings.Count(source, "\n") > linesOfFile {
		return prose{}, errTooOdd
	}
	c := newCleaner(to)
	if found := settings.FindStringSubmatch(source); found != nil {
		source = source[len(found[0]):]
		c.start(element{as: "pre"})
		c.say(strings.TrimSuffix(found[1], "\n"))
		c.end(0)
	}
	pc := &references{Context: parser.NewContext()}
	c.source = []byte(source)
	root := markdown.Parse(text.NewReader(c.source), parser.WithContext(pc))
	if c.Hidden, _ = pc.Get(notes).(int); c.Hidden > mostNotes {
		return prose{}, errTooOdd
	}
	c.write(root)
	c.end(0)
	if c.full() {
		return prose{}, errTooOdd
	}
	c.Hidden += pc.again
	for _, r := range pc.References() {
		if !c.used[util.ToLinkReference(r.Label())] {
			c.Hidden++
		}
	}
	c.HTML = template.HTML(c.made.String())
	return c.prose, nil
}

// write writes what the library has found.
func (c *cleaner) write(n ast.Node) {
	if c.full() {
		return
	}
	first, child := -1, n.FirstChild() // the first is the outermost element of this node
	ours := func(as string, attributes ...string) {
		if c.start(element{as: as}, attributes...); first < 0 {
			first = len(c.open) - 1
		}
	}
	switch n := n.(type) {
	case *ast.Heading:
		words, _ := c.plain(n)
		ours("h"+strconv.Itoa(min(6, n.Level+1)), "id", c.call(words))
	case *ast.Paragraph:
		ours("p")
	case *ast.Blockquote:
		if kind := c.important(n); kind != "" {
			ours("blockquote", "class", "important")
			ours("p", "class", "says")
			c.say(kind)
			c.end(first + 1)
			child = n.FirstChild()
		} else {
			ours("blockquote")
		}
	case *ast.List:
		switch {
		case !n.IsOrdered():
			ours("ul")
		case n.Start == 1:
			ours("ol")
		default:
			start := strconv.Itoa(n.Start)
			ours("ol", "start", start, "class", large(start))
		}
	case *ast.ListItem:
		ours("li")
	case *ast.ThematicBreak:
		c.rule()
	case *ast.CodeBlock:
		ours("pre")
		ours("code")
		c.say(c.lines(n.Lines()))
	case *ast.FencedCodeBlock:
		if n.Info != nil {
			if about := strings.Fields(string(n.Info.Value(c.source))); len(about) > 1 || len(about) == 1 && !aName.MatchString(about[0]) { // the first is the language
				c.Hidden++
			}
		}
		ours("pre")
		ours("code")
		c.say(c.lines(n.Lines()))
	case *ast.HTMLBlock:
		all := c.lines(n.Lines())
		if n.HasClosure() {
			all += string(n.ClosureLine.Value(c.source))
		}
		c.html(all)
		return // what it begins goes on
	case *ast.RawHTML:
		c.html(c.lines(n.Segments))
		return
	case *ast.Text:
		c.say(c.letters(n))
		if n.HardLineBreak() {
			c.alone("br")
		}
		if n.HardLineBreak() || n.SoftLineBreak() {
			c.say("\n")
		}
	case *ast.CodeSpan:
		words, _ := c.plain(n)
		ours("code")
		c.say(words)
		child = nil
	case *ast.Emphasis:
		ours([]string{"em", "strong"}[n.Level-1])
	case *extended.Strikethrough:
		ours("del")
	case *ast.AutoLink:
		to := string(util.URLEscape(n.URL(c.source), false))
		if n.AutoLinkType == ast.AutoLinkEmail {
			to = "mailto:" + to
		}
		if c.find("a") < 0 { // one in a link is a part of its words
			c.link(element{}, to, "")
			first = len(c.open) - 1
		}
		c.say(string(n.Label(c.source)))
	case *ast.Link:
		c.refers(n.Reference)
		to, title := c.leads(n.Destination, n.Title)
		if c.link(element{}, to, title) {
			c.Hidden++
		}
		first = len(c.open) - 1
	case *ast.Image:
		c.refers(n.Reference)
		says, more := c.plain(n)
		c.Hidden += more
		to, title := c.leads(n.Destination, n.Title)
		if c.picture(to, c.words(says), title, "", "") {
			c.Hidden++
		}
		child = nil
	case *extended.Table:
		ours("table")
		c.write(child)
		if child = child.NextSibling(); child != nil {
			ours("tbody")
		}
	case *extended.TableHeader:
		ours("thead")
		ours("tr")
	case *extended.TableRow:
		ours("tr")
		if last := n.LastChild().Lines(); last.Len() > 0 { // the library leaves out what is beyond the last column
			rest, _, _ := bytes.Cut(c.source[last.At(0).Stop:], []byte("\n"))
			if len(bytes.Trim(rest, "| \t\r")) > 0 {
				c.Hidden++
			}
		}
	case *extended.TableCell:
		as, side := "td", ""
		if _, above := n.Parent().(*extended.TableHeader); above {
			as = "th"
		}
		if n.Alignment == extended.AlignCenter || n.Alignment == extended.AlignRight {
			side = n.Alignment.String()
		}
		ours(as, "class", side)
	case *extended.TaskCheckBox:
		c.box(n.IsChecked, "box of-list") // it is always where its thing begins
		c.say(" ")
	case *extended.FootnoteLink:
		c.room("a")
		ours("sup", "id", "in-"+sign(n.Index, n.RefIndex))
		ours("a", "href", "#in-"+footnote(n.Index))
		c.say(strconv.Itoa(n.Index))
	case *extended.FootnoteList:
		c.end(0)
		ours("div", "class", "footnotes")
		c.rule()
		ours("ol")
	case *extended.Footnote:
		if c.Hidden--; !aName.Match(n.Ref) { // the page has a number instead
			c.Hidden++
		}
		ours("li", "id", "in-"+footnote(n.Index), "value", strconv.Itoa(n.Index))
	case *extended.FootnoteBacklink:
		c.say("\u00a0")
		ours("a", "href", "#in-"+sign(n.Index, n.RefIndex))
		c.say("↩")
	}
	for ; child != nil; child = child.NextSibling() {
		c.write(child)
	}
	if first >= 0 && len(c.open) > first {
		c.end(first)
	}
}

// footnote is where one is, and sign where the text says that there is one.
func footnote(index int) string { return "fn:" + strconv.Itoa(index) }

func sign(index, which int) string { return "fnref" + strconv.Itoa(which) + ":" + strconv.Itoa(index) }

func (c *cleaner) lines(lines *text.Segments) string {
	var all strings.Builder
	for _, line := range lines.Sliced(0, lines.Len()) {
		all.Write(line.Value(c.source))
	}
	return all.String()
}

// plain returns only the words in a node, and how many other things are in it.
func (c *cleaner) plain(n ast.Node) (words string, more int) {
	var all strings.Builder
	var add func(ast.Node)
	add = func(n ast.Node) {
		for child := n.FirstChild(); child != nil; child = child.NextSibling() {
			switch child := child.(type) {
			case *ast.Text:
				if all.WriteString(c.letters(child)); child.HardLineBreak() || child.SoftLineBreak() {
					all.WriteString("\n")
				}
			case *ast.AutoLink:
				all.Write(child.Label(c.source))
			case *ast.CodeSpan, *ast.Emphasis, *extended.Strikethrough:
				add(child)
			case *ast.Link:
				more++
				add(child)
			default:
				more++
			}
		}
	}
	add(n)
	return all.String(), more
}

func (c *cleaner) letters(n *ast.Text) string {
	if n.IsRaw() {
		return string(n.Segment.Value(c.source))
	}
	return c.decoded(n.Segment.Value(c.source))
}

// decoded returns what somebody means who writes \* or &amp;.
func (c *cleaner) decoded(source []byte) string {
	if bytes.IndexAny(source, "\\&") < 0 {
		return string(source)
	}
	c.decoder.Reset(&c.letter)
	output.DefaultWriter.Write(c.decoder, source)
	_ = c.decoder.Flush()
	defer c.letter.Reset()
	return html.UnescapeString(c.letter.String())
}

// leads returns the address and the title of a link, and counts how long all of them are. One can stand in many places.
func (c *cleaner) leads(to, title []byte) (string, string) {
	c.addresses += len(to) + len(title)
	return string(util.URLEscape(to, true)), c.words(c.decoded(title))
}

// refers is for a link whose address stands elsewhere in the text. Its name isn't on the page.
func (c *cleaner) refers(r *ast.ReferenceLink) {
	if r == nil {
		return
	}
	c.used[util.ToLinkReference(r.Value)] = true
	if r.Type == ast.ReferenceLinkFull && !aName.Match(r.Value) {
		c.Hidden++
	}
}

var important = regexp.MustCompile(`(?i)^[ \t]*\[!(NOTE|TIP|IMPORTANT|WARNING|CAUTION)\][ \t]*\n?$`)

// important says what a quotation is for, as people write it on GitHub. That line isn't a part of it then.
func (c *cleaner) important(n *ast.Blockquote) string {
	p, _ := n.FirstChild().(*ast.Paragraph)
	if p == nil {
		return ""
	}
	line := p.Lines().At(0)
	found := important.FindSubmatch(line.Value(c.source))
	if found == nil {
		return ""
	}
	for t, _ := p.FirstChild().(*ast.Text); t != nil && t.Segment.Start < line.Stop; t, _ = p.FirstChild().(*ast.Text) {
		p.RemoveChild(p, t)
	}
	if p.FirstChild() == nil {
		n.RemoveChild(n, p)
	}
	kind := strings.ToLower(string(found[1]))
	return strings.ToUpper(kind[:1]) + kind[1:]
}
