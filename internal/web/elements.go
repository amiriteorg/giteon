package web

import (
	"bufio"
	"bytes"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/net/html"
)

// cleaner writes the HTML of a text. It ends by itself what a browser would end, so a browser makes of it exactly what is written here, and
// nothing in a text gets out of its place. What the text has and the page doesn't, it counts.
type cleaner struct {
	prose
	to        whereTo
	source    []byte
	made      strings.Builder
	open      []element
	said      strings.Builder  // text that isn't in made yet, because what comes next can change how it looks
	code      int              // so many of the open elements are for code
	heading   *strings.Builder // what the open one says, if it is from HTML
	first     int              // where the text in a pre begins
	seen      int              // so many times, there was something for people to see
	bare      int              // the same without what has a title of its own. Nobody can read another one there
	addresses int              // bytes of them and of the titles of links
	odd       bool             // nobody writes this
	used      map[string]bool  // addresses that stand elsewhere in the text, by their names
	pictures  map[string]bool
	again     map[string]int // anchors of headings
	decoder   *bufio.Writer
	letter    bytes.Buffer
}

func newCleaner(to whereTo) *cleaner {
	return &cleaner{to: to, first: -1, used: map[string]bool{}, pictures: map[string]bool{}, again: map[string]int{}, decoder: bufio.NewWriter(nil)}
}

// element is one that isn't at its end.
type element struct {
	name   string // as a tag in the text calls it, or nothing if it is from Markdown
	as     string // as the page calls it, or nothing if it isn't there
	leads  bool   // somebody who points at it sees where it leads
	titled bool   // and what else it says
	named  bool   // it gets its anchor at the end
	stray  bool   // a part of a list that stands in none
	seen   int    // as it was at the beginning
	bare   int    // the same
}

// tag is what stands on the page. The whole text can be in a list, and a browser would end that for a stray part of one.
func (e element) tag() string {
	if e.stray {
		return "div"
	}
	return e.as
}

func names(list string) map[string]bool {
	all := map[string]bool{}
	for name := range strings.FieldsSeq(list) {
		all[name] = true
	}
	return all
}

var (
	// allowed are the elements that stay as they are. A text needs no others.
	allowed = names(`p ul ol li blockquote pre code em strong b i u s del ins sub sup kbd samp var mark small q cite dfn abbr table caption thead tbody tfoot tr th td details
		summary dl dt dd div figure figcaption`)
	renamed = map[string]string{"center": "div", "strike": "s", "tt": "code", "h1": "h2", "h2": "h3", "h3": "h4", "h4": "h5", "h5": "h6", "h6": "h6"}
	// blocks end a paragraph.
	blocks = names("p ul ol li blockquote pre table caption thead tbody tfoot tr th td details summary dl dt dd div figure figcaption h2 h3 h4 h5 h6")
	parts  = names("caption thead tbody tfoot tr th td")
	heads  = names("h2 h3 h4 h5 h6")
	// silent are those that go with what is in them. For most, a browser doesn't read that as HTML.
	silent = names("script style iframe noembed noframes noscript textarea title xmp plaintext svg math")
	// others are left out, and what is in them stays. Whatever isn't in any of these lists is no HTML, such as <name>, so it stands there as it is.
	others = names(`a img br wbr hr input span font big blink nobr marquee acronym bdi bdo ruby rb rp rt rtc time address article aside footer header hgroup main nav search
		section picture source video audio track map area canvas col colgroup html head body meta link form fieldset legend label button select option optgroup dialog`)
)

// find looks for the innermost open element with one of these names.
func (c *cleaner) find(names ...string) int {
	for i, e := range slices.Backward(c.open) {
		if slices.Contains(names, e.as) {
			return i
		}
	}
	return -1
}

// inside is the innermost open element that is on the page.
func (c *cleaner) inside() (at int, as string) {
	for i, e := range slices.Backward(c.open) {
		if e.as != "" {
			return i, e.as
		}
	}
	return -1, ""
}

func (c *cleaner) push(e element) {
	if c.open = append(c.open, e); len(c.open) > deepestPage {
		c.odd = true
	}
	if e.as == "pre" || e.as == "code" || e.as == "kbd" || e.as == "samp" {
		c.code++
	}
}

// end closes all elements from there on.
func (c *cleaner) end(from int) {
	c.flush()
	for len(c.open) > from {
		e := c.open[len(c.open)-1]
		if e.named { // only now, Giteon knows what it says
			c.anchor(c.call(c.heading.String()))
			c.heading = nil
		}
		if e.leads && e.seen == c.seen || e.titled && e.bare == c.bare { // nobody can point at it
			c.Hidden++
		}
		if e.titled {
			c.bare = e.bare
		}
		if c.open = c.open[:len(c.open)-1]; e.as != "" {
			c.made.WriteString("</" + e.tag() + ">")
		}
		if e.as == "pre" || e.as == "code" || e.as == "kbd" || e.as == "samp" {
			c.code--
		}
	}
}

// endParagraph is what each block does.
func (c *cleaner) endParagraph() {
	if i := c.find("p"); i >= 0 {
		c.end(i)
	}
}

// room makes room for an element, as a browser does. A part of a table can't be anywhere else.
func (c *cleaner) room(as string) bool {
	if parts[as] {
		return c.inTable(as)
	}
	c.inCell()
	switch {
	case as == "a":
		for i, e := range slices.Backward(c.open) {
			if e.as == "a" {
				c.end(i)
				break
			} else if parts[e.as] {
				break
			}
		}
	case as == "li", as == "dt", as == "dd":
		for i, e := range slices.Backward(c.open) {
			if e.as == as || as != "li" && (e.as == "dt" || e.as == "dd") {
				c.end(i)
				break
			} else if blocks[e.as] && e.tag() != "div" && e.as != "p" {
				break
			}
		}
	case heads[as]:
		c.endParagraph()
		if i, in := c.inside(); heads[in] {
			c.end(i)
		}
	}
	if blocks[as] {
		c.endParagraph()
	}
	return true
}

// inTable makes room for a part of a table.
func (c *cleaner) inTable(as string) bool {
	in := c.find("table")
	if in < 0 {
		return false
	}
	switch as {
	case "tr":
		in = max(in, c.find("thead", "tbody", "tfoot"))
	case "td", "th":
		if row := c.find("tr"); row > in {
			in = row
		} else {
			in = max(in, c.find("thead", "tbody", "tfoot"))
		}
	}
	c.end(in + 1)
	if (as == "tr" || as == "td" || as == "th") && c.open[in].as == "table" {
		c.begin("tbody")
		c.push(element{as: "tbody"})
	}
	if _, in := c.inside(); (as == "td" || as == "th") && in != "tr" {
		c.begin("tr")
		c.push(element{as: "tr"})
	}
	return true
}

// inCell makes a cell if somebody writes into a table between them. A browser would put that in front of the table.
func (c *cleaner) inCell() {
	if _, in := c.inside(); in == "table" || in != "td" && in != "th" && in != "caption" && parts[in] {
		c.inTable("td")
		c.begin("td")
		c.push(element{as: "td"})
	}
}

// start writes an element, if it has a name on the page and can be here.
func (c *cleaner) start(e element, attributes ...string) bool {
	c.flush()
	if e.as != "" && !c.room(e.as) {
		e.as = ""
	}
	e.stray = e.as == "li" && c.find("ul", "ol") < 0 || (e.as == "dt" || e.as == "dd") && c.find("dl") < 0
	if e.as != "" {
		c.begin(e.tag(), attributes...)
		for i := 0; i < len(attributes); i += 2 {
			e.leads = e.leads || attributes[i] == "href"
			e.titled = e.titled || attributes[i] == "title" && attributes[i+1] != ""
		}
	}
	e.seen, e.bare = c.seen, c.bare
	if e.named = heads[e.as] && e.name != "" && c.heading == nil; e.named {
		c.heading = &strings.Builder{}
	}
	if c.push(e); e.as == "pre" {
		c.first = c.made.Len()
	}
	return e.as != ""
}

// alone writes an element that has nothing in it.
func (c *cleaner) alone(name string) {
	c.inCell()
	c.begin(name)
}

func (c *cleaner) rule() {
	c.endParagraph()
	c.alone("hr")
}

// anchor is for links that lead to this place.
func (c *cleaner) anchor(id string) {
	if id != "" {
		c.inCell()
		c.begin("span", "id", id)
		c.made.WriteString("</span>")
	}
}

// stop ends what a tag in the text ends.
func (c *cleaner) stop(name string) {
	for i, e := range slices.Backward(c.open) {
		if e.name == name {
			c.end(i)
			return
		} else if e.as == "table" {
			return
		}
	}
}

func (c *cleaner) begin(name string, attributes ...string) {
	c.flush()
	c.made.WriteString("<" + name)
	for i := 0; i < len(attributes); i += 2 {
		is, value := attributes[i], attributes[i+1]
		if value == "" && is != "alt" { // without one, programs for blind people would read the address of a picture
			continue
		} else if is == "id" {
			value = c.to.own + value
		} else if within, found := strings.CutPrefix(value, "#"); found && is == "href" {
			value = "#" + c.to.own + within
		}
		c.made.WriteString(" " + is + `="` + html.EscapeString(value) + `"`)
	}
	c.made.WriteString(">")
}

// say writes text.
func (c *cleaner) say(text string) {
	if strings.Trim(text, " \t\n") != "" {
		c.inCell()
	}
	c.said.WriteString(text)
	if c.heading != nil {
		c.heading.WriteString(text)
	}
}

func (c *cleaner) flush() {
	if c.said.Len() == 0 {
		return
	}
	text := c.said.String()
	c.said.Reset()
	shown, found := inProse(text)
	if c.code > 0 {
		shown, found = visible(text, "\n\t")
	}
	c.Unseen = c.Unseen || found
	if strings.TrimSpace(shown) != "" {
		c.sees()
	}
	if c.made.Len() == c.first { // a browser leaves out the first newline in a pre
		if shown = strings.TrimPrefix(shown, "\n"); strings.HasPrefix(shown, "\n") {
			shown = "\n" + shown
		}
	}
	c.made.WriteString(html.EscapeString(shown))
}

// sees is for everything that people see.
func (c *cleaner) sees() {
	c.seen++
	c.bare++
}

func (c *cleaner) full() bool {
	return c.odd || c.made.Len()+c.said.Len() > mostMade || c.addresses > mostMade
}

// html cleans a piece of HTML. What it begins can end in a later one.
func (c *cleaner) html(source string) {
	z := html.NewTokenizer(strings.NewReader(source))
	without := "" // the element that is left out with everything in it
	for !c.full() {
		kind, raw := z.Next(), string(z.Raw())
		if without != "" && kind != html.ErrorToken {
			if name, _ := z.TagName(); kind == html.EndTagToken && string(name) == without {
				without = ""
			}
			continue
		}
		switch kind {
		case html.ErrorToken:
			if without == "" {
				c.say(raw) // a tag that doesn't end
			}
			return
		case html.TextToken:
			c.say(string(z.Text()))
		case html.CommentToken, html.DoctypeToken:
			c.Hidden++
		case html.StartTagToken, html.SelfClosingTagToken:
			if t := z.Token(); silent[t.Data] {
				c.Hidden++
				without = t.Data
			} else if !isHTML(t.Data) {
				c.say(raw)
			} else {
				c.tag(t, raw)
			}
		case html.EndTagToken:
			if name, _ := z.TagName(); !isHTML(string(name)) {
				c.say(raw)
			} else {
				if strings.Trim(raw[2+len(name):], " \t\r\n\f/>") != "" {
					c.Hidden++
				}
				c.stop(string(name))
			}
		}
	}
}

func isHTML(name string) bool {
	return allowed[name] || renamed[name] != "" || silent[name] || others[name]
}

// tag writes an element of the text.
func (c *cleaner) tag(t html.Token, raw string) {
	a := attributesOf(t, raw)
	switch name := t.Data; name {
	case "br", "wbr":
		c.alone(name)
	case "hr":
		c.rule()
	case "input":
		if strings.EqualFold(a.left["type"], "checkbox") {
			c.box(a.has("checked"), "box")
			delete(a.left, "type")
		} else {
			a.lost = true
		}
	case "img":
		lost := c.picture(a.take("src"), c.words(a.take("alt")), c.words(a.take("title")), a.size("width"), a.size("height"))
		a.lost = a.lost || lost
	case "a":
		id := a.anchor("id")
		if id == "" {
			id = a.anchor("name")
		}
		c.anchor(id)
		lost := c.link(element{name: "a"}, a.take("href"), c.words(a.take("title")))
		a.lost = a.lost || lost
	default:
		as := renamed[name]
		if allowed[name] {
			as = name
		}
		if as == "" {
			break
		}
		kept := append([]string{"id", a.anchor("id"), "title", c.words(a.take("title"))}, a.sides(name)...)
		if !c.start(element{name: name, as: as}, kept...) && (kept[1] != "" || kept[3] != "") {
			a.lost = true
		}
	}
	if last := len(c.open) - 1; t.Type == html.SelfClosingTagToken && last >= 0 && c.open[last].name == t.Data { // whoever writes this expects it
		c.end(last)
	}
	if a.hides() {
		c.Hidden++
	}
}

// link begins one, and says whether something about it isn't on the page.
func (c *cleaner) link(e element, from, title string) (lost bool) {
	to := ""
	if from = strings.TrimSpace(from); from != "" {
		to = c.to.link(from)
	}
	if to != "" {
		e.as = "a"
	}
	return !c.start(e, "href", to, "title", title) && (from != "" || title != "") || partly(from)
}

// partly says whether the page leaves something of an address out. It only names the file that somebody finds there.
func partly(from string) bool {
	u, err := url.Parse(from)
	return err == nil && u.Scheme == "" && u.Host == "" && (u.User != nil || u.RawQuery != "" && u.RawQuery != "raw=true" || leaves(u.Path))
}

// leaves says whether an address goes into a folder and out of it again.
func leaves(path string) bool {
	in := 0
	for name := range strings.SplitSeq(path, "/") {
		switch {
		case name == "" || name == ".":
		case name != "..":
			in++
		case in > 0:
			return true
		}
	}
	return false
}

// attributes are those of a tag in the text.
type attributes struct {
	left map[string]string // that nobody has used yet
	lost bool              // something in them isn't on the page
}

// inTag finds each attribute in a tag without its name.
var inTag = regexp.MustCompile(`[^\s/][^\s/=]*(?:\s*=\s*(?:"[^"]*"|'[^']*'|\S*))?`)

func attributesOf(t html.Token, raw string) *attributes {
	a := &attributes{left: map[string]string{}}
	for _, one := range t.Attr {
		a.left[one.Key] = one.Val
	}
	raw = strings.TrimSuffix(strings.TrimSuffix(raw[1+len(t.Data):], ">"), "/")
	a.lost = len(inTag.FindAllStringIndex(raw, -1)) != len(a.left) // if one is there twice, a browser takes the first
	return a
}

func (a *attributes) has(name string) bool {
	_, found := a.left[name]
	return found
}

func (a *attributes) take(name string) string {
	value := a.left[name]
	delete(a.left, name)
	return value
}

// anchor takes one that can be on the page.
func (a *attributes) anchor(name string) string {
	id := anchor(a.left[name])
	if id != "" && !aWord.MatchString(a.take(name)) {
		a.lost = true // it is there, but nobody sees it
	}
	return id
}

var (
	number = regexp.MustCompile(`^[0-9]{1,9}$`)
	share  = regexp.MustCompile(`^([0-9]{1,4})(%|px)?$`)
	length = regexp.MustCompile(`^[0-9.]{0,7}(%|px|em|rem)?$`)
	yes    = regexp.MustCompile(`^(true|false|checked|disabled|open|nowrap|noshade)?$`)
	colour = regexp.MustCompile(`(?i)^(#?[0-9a-f]{3,8}|black|silver|gr[ae]y|white|maroon|red|purple|fuchsia|green|lime|olive|yellow|navy|blue|teal|aqua|orange)$`)
	// aName is what nobody misses if the page doesn't show it, such as the language of some code. Whoever writes more there has something to say.
	aName = regexp.MustCompile(`^[\pL\pN._+#/,-]{0,60}( [\pL\pN._+#/,-]{1,20})?$`)
	aWord = regexp.MustCompile(`^[\pL\pN._+#/,-]{0,60}$`)
)

// harmless are attributes that the page can leave out without a word, if that is all that is in them.
var harmless = map[string]*regexp.Regexp{
	"align": regexp.MustCompile(`(?i)^(left|center|right|justify|top|middle|bottom)$`), "valign": regexp.MustCompile(`(?i)^(top|middle|bottom|baseline)$`),
	"width": length, "height": length, "border": length, "cellpadding": length, "cellspacing": length, "hspace": length, "vspace": length, "size": length, "bgcolor": colour, "color": colour,
	"target": regexp.MustCompile(`^_(blank|self|parent|top)$`), "rel": regexp.MustCompile(`^((nofollow|noopener|noreferrer) ?)+$`), "loading": regexp.MustCompile(`^(lazy|eager)$`),
	"decoding": regexp.MustCompile(`^(async|sync|auto)$`), "type": regexp.MustCompile(`^(1|disc|circle|square)$`), "dir": regexp.MustCompile(`^(ltr|rtl|auto)$`), "checked": yes, "disabled": yes, "open": yes, "nowrap": yes, "noshade": yes, "lang": regexp.MustCompile(`^[A-Za-z]{2,3}(-[A-Za-z0-9]{2,4})?$`),
	"role": regexp.MustCompile(`^(presentation|none|img)$`), "class": aName, "id": aWord, "name": aWord,
}

// hides says whether there is something in them that an agent reads and a person doesn't.
func (a *attributes) hides() bool {
	for name, value := range a.left {
		if plain := harmless[name]; plain == nil || !plain.MatchString(strings.TrimSpace(value)) {
			return true
		}
	}
	return a.lost
}

// size is for pictures.
func (a *attributes) size(name string) string {
	found := share.FindStringSubmatch(a.left[name])
	if found == nil {
		return ""
	}
	delete(a.left, name)
	return found[1] + strings.TrimSuffix(found[2], "px")
}

// sides are the attributes that say where something stands.
func (a *attributes) sides(name string) (list []string) {
	class := ""
	if side := strings.ToLower(a.left["align"]); name == "center" || side == "center" {
		class = "center"
	} else if side == "right" {
		class = side
	}
	for _, one := range map[string][]string{"td": {"colspan", "rowspan"}, "th": {"colspan", "rowspan"}, "ol": {"start"}, "li": {"value"}}[name] {
		if value := a.left[one]; number.MatchString(value) && (name != "td" && name != "th" || len(value) <= 3) {
			if list = append(list, one, a.take(one)); name == "ol" || name == "li" {
				class = strings.TrimSpace(class + " " + large(value))
			}
		}
	}
	if name == "details" && a.has("open") {
		list = append(list, "open", "open")
	}
	return append(list, "class", class)
}

// large is how the page calls a list with numbers that have no room beside it.
func large(number string) string {
	if len(number) > 2 {
		return "large"
	}
	return ""
}

// words are the value of an attribute that somebody can read.
func (c *cleaner) words(value string) string {
	shown, found := visible(strings.Join(strings.Fields(value), " "), "")
	c.Unseen = c.Unseen || found
	return shown
}

// anchor is where a link within the text leads. The beginning keeps it apart from what the page itself calls so.
func anchor(name string) string {
	if name == "" {
		return ""
	}
	return "in-" + strings.ToLower(name)
}

// call returns the anchor of a heading, as on GitHub. Each one has another.
func (c *cleaner) call(words string) string {
	name := strings.Map(func(r rune) rune {
		switch {
		case r == ' ' || r == '\n':
			return '-'
		case r == '-' || r == '_' || unicode.In(r, unicode.L, unicode.N, unicode.M):
			return unicode.ToLower(r)
		}
		return -1
	}, strings.TrimSpace(words))
	if anchor(name) == "" {
		return ""
	}
	n, taken := c.again[name]
	if !taken {
		c.again[name] = 1
		return anchor(name)
	}
	for ; ; n++ {
		if next := name + "-" + strconv.Itoa(n); c.again[next] == 0 {
			c.again[name], c.again[next] = n+1, 1
			return anchor(next)
		}
	}
}

// box is for a thing to do.
func (c *cleaner) box(done bool, kind string) {
	sign, says := "☐", "To do: "
	if done {
		sign, says = "☑", "Done: "
	}
	c.inCell()
	c.flush()
	c.sees()
	c.made.WriteString(`<span class="` + kind + `">` + sign + `</span><span class="hidden">` + says + "</span>")
}

// picture shows one that is in the repository. Any other leads to where it is: if it came by itself, the page would tell somebody else who
// reads it, and when. It says whether something about it isn't on the page.
func (c *cleaner) picture(from, says, title, width, height string) (lost bool) {
	from = strings.TrimSpace(from)
	shown, to := "", ""
	if from != "" {
		shown, to = c.to.picture(from), c.to.link(from)
	}
	if shown != "" && !c.pictures[shown] {
		if len(c.pictures) == mostPictures {
			shown = ""
		} else {
			c.pictures[shown] = true
		}
	}
	lost = partly(from)
	c.inCell()
	if c.find("a") >= 0 {
		to = ""
	}
	if shown != "" && says != title { // nobody sees what it says instead of itself
		title = strings.TrimSpace(says + "\n" + title)
	}
	if to == "" && (shown == "" || !onlyName(from)) { // nor where it is
		if len(from) <= longestQuoted {
			title = strings.TrimSpace(title + "\n" + c.words(from))
		} else {
			lost = true
		}
	}
	if c.seen++; title == "" {
		c.bare++
	}
	if to != "" {
		c.begin("a", "href", to)
	}
	if shown == "" {
		if says == "" {
			says = "A picture"
		}
		c.begin("span", "class", "picture", "title", title)
		c.made.WriteString(html.EscapeString(says) + "</span>")
	} else {
		c.begin("img", "src", shown, "alt", says, "title", title, "width", width, "height", height, "loading", "lazy")
		if aNumber.MatchString(says) {
			c.made.WriteString(` <span class="picture">` + html.EscapeString(says) + "</span>")
		}
	}
	if to != "" {
		c.made.WriteString("</a>")
	}
	return lost
}

// aNumber finds what may name an issue or a pull request. The forge can close it, even if only the words of a picture say so.
var aNumber = regexp.MustCompile(`[#!/][0-9]`)

// isName is for the name of a link or a note, which isn't on the page. The forge knows lists that Giteon doesn't. So what is a name here can be
// a word there, and the forge acts on words.
func isName(name []byte) bool { return aName.Match(name) && !aNumber.Match(name) }

// onlyName says whether the address of a picture has nothing but the name of a file in it.
func onlyName(from string) bool {
	u, err := url.Parse(from)
	return err == nil && aWord.MatchString(u.Path+"#"+u.Fragment)
}

const longestQuoted = 300 // bytes of an address that only stands beside something
