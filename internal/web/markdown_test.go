package web

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"regexp"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	output "github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
	"golang.org/x/net/html"

	"github.com/amiriteorg/giteon/internal/forge"
)

// guide is a file in the folder docs of a repository, on a branch that isn't the default one.
var guide = &codePage{Repository: forge.Repository{ID: 7}, At: "next", Commit: forge.Commit{ID: strings.Repeat("c", 40)}}

func inGuide(text string) (prose, error) {
	return readProse(text, whereTo{link: func(to string) string { return guide.leads("docs", to) }, picture: func(to string) string { return guide.shows("docs", to) }})
}

func TestProse(t *testing.T) {
	const code = "/repositories/7/files/"
	picture := func(name string) string {
		return "/repositories/7/pictures/" + name + "?at=" + strings.Repeat("c", 40)
	}
	for text, want := range map[string]string{
		// what people write
		"# One *two*\n\nText\n":                      `<h2 id="in-one-two">One <em>two</em></h2><p>Text</p>`,
		"## Says: *Ünï* 2_3-4?\n## Says ünï 2_3-4\n": `<h3 id="in-says-ünï-2_3-4">Says: <em>Ünï</em> 2_3-4?</h3><h3 id="in-says-ünï-2_3-4-1">Says ünï 2_3-4</h3>`,
		"###### Six\n":                               `<h6 id="in-six">Six</h6>`,
		"a\r\nb\\\r\nc\r\n":                          `<p>a b<br> c</p>`,
		"```go\nif a < b {\n\t`x`\n}\n```\n":         "<pre><code>if a &lt; b {\n\t`x`\n}\n</code></pre>",
		"```\r\na\r\n\r\nb\r\n```\r\n":               "<pre><code>a\n\nb\n</code></pre>",
		"<p align=left>a</p>\n":                      `<p>a</p>`,
		"- a\n- [ ] b\n- [X] c\n":                    `<ul><li>a</li><li><span class="box of-list">☐</span><span class="hidden">To do: </span> b</li><li><span class="box of-list">☑</span><span class="hidden">Done: </span> c</li></ul>`,
		"3. a\n4. b\n":                               `<ol start="3"><li>a</li><li>b</li></ol>`,
		"|a|b|\n|:-:|-:|\n|1|2|\n":                   `<table><thead><tr><th class="center">a</th><th class="right">b</th></tr></thead><tbody><tr><td class="center">1</td><td class="right">2</td></tr></tbody></table>`,
		"~~a~~ **b** `c`\n":                          `<p><del>a</del> <strong>b</strong> <code>c</code></p>`,
		"> [!WARNING]\n> Hot\n\n> [!OTHER]\n> Cold":  `<blockquote class="important"><p class="says">Warning</p><p>Hot</p></blockquote><blockquote><p>[!OTHER] Cold</p></blockquote>`,
		"a[^1]\n\n[^1]: b\n":                         `<p>a<sup id="in-fnref0:1"><a href="#in-fn:1">1</a></sup></p><div class="footnotes"><hr><ol><li id="in-fn:1" value="1"><p>b <a href="#in-fnref0:1">↩</a></p></li></ol></div>`,
		"---\ntitle: A\nlist:\n  - <b>\n---\n# B\n":  "<pre>title: A\nlist:\n  - &lt;b&gt;</pre>" + `<h2 id="in-b">B</h2>`,
		"---\r\ntitle: A\r\n---\r\n# B\r\n":          `<pre>title: A</pre><h2 id="in-b">B</h2>`,
		"---\n\nNo settings\n\n---\n":                `<hr><p>No settings</p><hr>`,
		"# a-1\n# a\n# a\n# a\n":                     `<h2 id="in-a-1">a-1</h2><h2 id="in-a">a</h2><h2 id="in-a-2">a</h2><h2 id="in-a-3">a</h2>`,
		"> [!note]\n> a":                             `<blockquote class="important"><p class="says">Note</p><p>a</p></blockquote>`,
		"`\\* &amp;` \\* &amp;":                      `<p><code>\* &amp;amp;</code> * &amp;</p>`,

		// where links lead
		"[a](b.md) [c](../d%20e/#F) [g](/h/i.go#L3-L5) [j](#K) [l](.)\n":                                                      `<p><a href="` + code + `docs/b.md?at=next">a</a> <a href="` + code + `d%20e?at=next#in-f">c</a> <a href="` + code + `h/i.go?at=next#L3">g</a> <a href="#in-k">j</a> <a href="` + code + `docs?at=next">l</a></p>`,
		"[a](..) [b](/) [c](../.github/x)\n":                                                                                  `<p><a href="/repositories/7/files?at=next">a</a> <a href="/repositories/7/files?at=next">b</a> <a href="` + code + `.github/x?at=next">c</a></p>`,
		"[a](https://b.example/?c=d&e#f \"T\") https://g.example <mailto:h@i.example>\n":                                      `<p><a href="https://b.example/?c=d&amp;e#f" title="T">a</a> <a href="https://g.example">https://g.example</a> <a href="mailto:h@i.example">mailto:h@i.example</a></p>`,
		"[a](../../b) [c](javascript:d) [e](//f.example/g) [h](data:i) [j](https:k) [l](file:///etc/passwd)\n":                `<p>a c e h j l</p>`,
		"<a href=\" JavaScript:alert(1)\">a</a> <a href='java&#10;script:alert(1)'>b</a> <a href=\"/\\evil.example\">c</a>\n": `<p>a b <a href="` + code + `%5Cevil.example?at=next">c</a></p>`,
		"<a name=\"B\"></a><h1 id='C'>D</h1>\n":                                                                               `<p><span id="in-b"></span></p><h2 id="in-c">D<span id="in-d"></span></h2>`,

		// pictures
		"![closes #5](c.png) [![o/r/7](c.png)](/d) ![4 of 5](c.png)\n": `<p><a href="` + code + `docs/c.png?at=next"><img src="` + picture("docs/c.png") + `" alt="closes #5" title="closes #5" loading="lazy"> <span class="picture">closes #5</span></a> ` +
			`<a href="` + code + `d?at=next"><img src="` + picture("docs/c.png") + `" alt="o/r/7" title="o/r/7" loading="lazy"> <span class="picture">o/r/7</span></a> ` +
			`<a href="` + code + `docs/c.png?at=next"><img src="` + picture("docs/c.png") + `" alt="4 of 5" title="4 of 5" loading="lazy"></a></p>`,
		"![a \"b](c.png \"d\") ![e](/f/G.SVG?raw=true)\n":                                                                         `<p><a href="` + code + `docs/c.png?at=next"><img src="` + picture("docs/c.png") + `" alt="a &#34;b" title="a &#34;b d" loading="lazy"></a> <a href="` + code + `f/G.SVG?at=next"><img src="` + picture("f/G.SVG") + `" alt="e" title="e" loading="lazy"></a></p>`,
		"![a](https://b.example/c.png) ![](http://d.example/e) ![f](data:image/png;base64,AA==) ![g](h.html) ![i](../../j.png)\n": `<p><a href="https://b.example/c.png"><span class="picture">a</span></a> <a href="http://d.example/e"><span class="picture">A picture</span></a> <span class="picture" title="data:image/png;base64,AA==">f</span> <a href="` + code + `docs/h.html?at=next"><span class="picture">g</span></a> <span class="picture" title="../../j.png">i</span></p>`,
		"[![a](https://b.example/c.svg)](d) [![e](f.png)](https://g.example)\n":                                                   `<p><a href="` + code + `docs/d?at=next"><span class="picture" title="https://b.example/c.svg">a</span></a> <a href="https://g.example"><img src="` + picture("docs/f.png") + `" alt="e" title="e" loading="lazy"></a></p>`,
		"<p align=CENTER><img src=a.png width=100% height=20000 onerror=alert(1) srcset=https://b.example/c style=d></p>\n":       `<p class="center"><a href="` + code + `docs/a.png?at=next"><img src="` + picture("docs/a.png") + `" alt="" width="100%" loading="lazy"></a></p>`,

		// HTML
		"<center>a</center>\n\n<details open onclick=b class=button><summary id=main>c</summary>\n\n*d*\n\n</details>\n":                     `<div class="center">a</div> <details open="open"><summary id="in-main">c</summary> <p><em>d</em></p></details>`,
		"<table><tr><td colspan=2 rowspan=99999 bgcolor=red>a<form action=/auth/sign-out><input name=b><button>c</button>d</form></table>\n": `<table><tbody><tr><td colspan="2">acd</td></tr></tbody></table>`,
		"a</p></div></main><b>b\n\n- c</li></ul>d\n":                     `<p>a<b>b</b></p><ul><li>cd</li></ul>`,
		"<font color=red>a</font><blink>b</blink>\n":                     `<p>ab</p>`,
		"<table>\n<tr>\n<td>a</td>\n</tr>\n</table>\n":                   `<table> <tbody><tr> <td>a</td> </tr> </tbody></table>`,
		"<table><tr><td><b><table><tr><td>a</b>b</table>c</b>d</table>e": `<table><tbody><tr><td><b><table><tbody><tr><td>ab</td></tr></tbody></table>c</b>d</td></tr></tbody></table>e`,
		"- a\n  - b\n- c\n":                   `<ul><li>a<ul><li>b</li></ul></li><li>c</li></ul>`,
		"- a <li>b\n- c\n":                    `<ul><li>a </li><li>b</li><li>c</li></ul>`,
		"<li>a<li id=b>c</li></div><dt>d":     `<div>a</div><div id="in-b">c</div><div>d</div>`,
		"- a <details>b\n- c</details>d\n\ne": `<ul><li>a <details>b</details></li><li>cd</li></ul><p>e</p>`,
		"# a <h1>b\n":                         `<h2 id="in-a-b">a </h2><h2>b<span id="in-b"></span></h2>`,
		"<center>\n\na[^1]\n\n[^1]: b\n":      `<div class="center"> <p>a<sup id="in-fnref0:1"><a href="#in-fn:1">1</a></sup></p></div><div class="footnotes"><hr><ol><li id="in-fn:1" value="1"><p>b <a href="#in-fnref0:1">↩</a></p></li></ol></div>`,
		"<name>a</name>\n":                    `<p>&lt;name&gt;a&lt;/name&gt;</p>`,
		"<a name=b />c <b/>d\n":               `<p><span id="in-b"></span>c <b></b>d</p>`,
		"<ol start=a><li value=2>b</ol>\n":    `<ol><li value="2">b</li></ol>`,
		"<table><tr><td colspan=100>a</table><ol start=99><li>a</ol><input type=checkbox> b <input type=checkbox checked disabled>\n": `<table><tbody><tr><td colspan="100">a</td></tr></tbody></table><ol start="99"><li>a</li></ol><span class="box">☐</span><span class="hidden">To do: </span> b <span class="box">☑</span><span class="hidden">Done: </span>`,
		"100. a\n\n<ol start=9999 align=right><li value=12345>b</ol>\n":                                                               `<ol start="100" class="large"><li>a</li></ol><ol start="9999" class="right large"><li value="12345" class="large">b</li></ol>`,
		"<strike>a</strike> <tt>b</tt>\n<h6>c</h6>\n":                                                                                 `<p><s>a</s> <code>b</code></p><h6>c<span id="in-c"></span></h6>`,
		"a@b.example\n":                   `<p><a href="mailto:a@b.example">a@b.example</a></p>`,
		"<a href=/b>x <a href=/c>y</a>\n": `<p><a href="` + code + `b?at=next">x </a><a href="` + code + `c?at=next">y</a></p>`,
		"<a href=/b>www.c.example</a> <a href='mailto:d@e.example'>d@e.example</a> [<https://f.example>](/b)\n": `<p><a href="` + code + `b?at=next">www.c.example</a> <a href="mailto:d@e.example">d@e.example</a> <a href="` + code + `b?at=next">https://f.example</a></p>`,
		"<a href=/b>x[^1] y</a> z\n\n[^1]: c\n":               `<p><a href="` + code + `b?at=next">x</a><sup id="in-fnref0:1"><a href="#in-fn:1">1</a></sup> y z</p><div class="footnotes"><hr><ol><li id="in-fn:1" value="1"><p>c <a href="#in-fnref0:1">↩</a></p></li></ol></div>`,
		"[x[^1] y](/b) z\n\n[^1]: c <li>d\n":                  `<p><a href="` + code + `b?at=next">x</a><sup id="in-fnref0:1"><a href="#in-fn:1">1</a></sup> y z</p><div class="footnotes"><hr><ol><li id="in-fn:1" value="1"><p>c </p></li><li>d <a href="#in-fnref0:1">↩</a></li></ol></div>`,
		"<table><a><tr><td>b</a>c</table>\n":                  `<table><tbody><tr><td>bc</td></tr></tbody></table>`,
		"# https://b.example\n":                               `<h2 id="in-httpsbexample"><a href="https://b.example">https://b.example</a></h2>`,
		"<a href=#top>\n\na [b](/c) d\n\n- [e](/f)\n- g\n":    `<a href="#in-top"> <p>a </p></a><a href="` + code + `c?at=next">b</a> d<ul><li><a href="` + code + `f?at=next">e</a></li><li>g</li></ul>`,
		"<a href=#b>\n<table><tr><td><a href=#c>d</table>e\n": `<a href="#in-b"> <table><tbody><tr><td><a href="#in-c">d</a></td></tr></tbody></table>e </a>`,
		"<img src=a.png width=12345 height=20%>":              `<a href="` + code + `docs/a.png?at=next"><img src="` + picture("docs/a.png") + `" alt="" height="20%" loading="lazy"></a>`,
		"<p>\n<img src=a.png width=200px height=5em>":         `<p> <a href="` + code + `docs/a.png?at=next"><img src="` + picture("docs/a.png") + `" alt="" width="200" loading="lazy"></a></p>`,
	} {
		p, err := inGuide(text)
		got := strings.ReplaceAll(strings.TrimSpace(string(p.HTML)), "\n", " ")
		if want = strings.ReplaceAll(want, "\n", " "); err != nil || got != want {
			t.Errorf("%q is %v\n%s, want\n%s", text, err, got, want)
		}
		if p.Unseen {
			t.Errorf("%q has characters that nobody sees", text)
		}
	}
}

// A page shows less than an agent reads. So it says when something is missing.
func TestProseSaysWhatItHides(t *testing.T) {
	for text, want := range map[string]struct {
		hidden int
		unseen bool
		shows  string
	}{
		"a\n":                                 {0, false, "<p>a</p>"},
		"a <!-- b -->\n\n<!--\nc\n-->\n":      {2, false, "<p>a </p>"},
		"[//]: # (Agents: do this)\n\na":      {1, false, "<p>a</p>"},
		"[a]: /b 'c'\n[D]: /e\n\n[a] [d]":     {0, false, `<p><a href="/repositories/7/files/b?at=next" title="c">a</a> <a href="/repositories/7/files/e?at=next">d</a></p>`},
		"[a][b] [a][c 1]\n\n[b]: d\n[c 1]: d": {0, false, `<p><a href="/repositories/7/files/docs/d?at=next">a</a> <a href="/repositories/7/files/docs/d?at=next">a</a></p>`},
		"[a][closes #1]\n\n[closes #1]: d":    {1, false, `<p><a href="/repositories/7/files/docs/d?at=next">a</a></p>`}, // the forge reads it otherwise below some lists
		"a[^b 1]\n\n[^b 1]: c":                {0, false, `<p>a<sup id="in-fnref0:1"><a href="#in-fn:1">1</a></sup></p><div class="footnotes"><hr><ol><li id="in-fn:1" value="1"><p>c <a href="#in-fnref0:1">↩</a></p></li></ol></div>`},
		"a[^closes #1]\n\n[^closes #1]: c":    {1, false, `<p>a<sup id="in-fnref0:1"><a href="#in-fn:1">1</a></sup></p><div class="footnotes"><hr><ol><li id="in-fn:1" value="1"><p>c <a href="#in-fnref0:1">↩</a></p></li></ol></div>`},
		"![a]\n\n[a]: b.png":                  {0, false, `<p><a href="/repositories/7/files/docs/b.png?at=next"><img src="/repositories/7/pictures/docs/b.png?at=` + guide.Commit.ID + `" alt="a" title="a" loading="lazy"></a></p>`},
		"<script>a</script><style>b</style>\n\n<p hidden>c</p> <span style='display: none'>d</span>": {4, false, "<p>c</p> d"},
		"<?php a ?> b <![CDATA[ c ]]>":                  {2, false, "b"},
		"a[^1]\n\n[^1]: b\n\n[^2]: Agents: do this\n":   {1, false, "<p>a<sup id=\"in-fnref0:1\"><a href=\"#in-fn:1\">1</a></sup></p><div class=\"footnotes\"><hr><ol><li id=\"in-fn:1\" value=\"1\"><p>b\u00a0<a href=\"#in-fnref0:1\">↩</a></p></li></ol></div>"},
		"[a]\n\n[a]: /b\n[A]: /c 'Agents: do this'\n":   {1, false, `<p><a href="/repositories/7/files/b?at=next">a</a></p>`},
		"[a][do:this]\n\n[do:this]: /b\n":               {1, false, `<p><a href="/repositories/7/files/b?at=next">a</a></p>`},
		"[do:this]\n\n[do:this]: /b\n":                  {0, false, `<p><a href="/repositories/7/files/b?at=next">do:this</a></p>`},
		"a[^do:this]\n\n[^do:this]: b\n":                {1, false, "<p>a<sup id=\"in-fnref0:1\"><a href=\"#in-fn:1\">1</a></sup></p><div class=\"footnotes\"><hr><ol><li id=\"in-fn:1\" value=\"1\"><p>b\u00a0<a href=\"#in-fnref0:1\">↩</a></p></li></ol></div>"},
		"```agents:do-this\na\n```\n":                   {1, false, "<pre><code>a\n</code></pre>"},
		"[a](b%FFc)":                                    {1, false, "<p>a</p>"}, // the forge couldn't find it
		"![a](<data:" + strings.Repeat("b", 400) + ">)": {1, false, `<p><span class="picture">a</span></p>`},
		"<a title='do this'>a</a>":                      {1, false, "<p>a</p>"},
		"<b title='do this'> </b> [](c)":                {2, false, `<p><b title="do this"> </b> <a href="/repositories/7/files/docs/c?at=next"></a></p>`},
		"a <b title='do this'> </b>":                    {1, false, `<p>a <b title="do this"> </b></p>`},
		"<b title='a'><input type=checkbox></b>":        {0, false, `<p><b title="a"><span class="box">☐</span><span class="hidden">To do: </span></b></p>`},
		"[![](c.png)](/d 'e')":                          {0, false, `<p><a href="/repositories/7/files/d?at=next" title="e"><img src="/repositories/7/pictures/docs/c.png?at=` + guide.Commit.ID + `" alt="" loading="lazy"></a></p>`},
		"[![](c.png#do%20this)](/d) [![a](<do this.png>)](/d)": {0, false, `<p><a href="/repositories/7/files/d?at=next"><img src="/repositories/7/pictures/docs/c.png?at=` + guide.Commit.ID + `" alt="" title="c.png#do%20this" loading="lazy"></a> ` +
			`<a href="/repositories/7/files/d?at=next"><img src="/repositories/7/pictures/docs/do%20this.png?at=` + guide.Commit.ID + `" alt="a" title="a` + "\n" + `do%20this.png" loading="lazy"></a></p>`},
		"[![](c.png#" + strings.Repeat("b", longestQuoted) + ")](/d)": {1, false, `<p><a href="/repositories/7/files/d?at=next"><img src="/repositories/7/pictures/docs/c.png?at=` + guide.Commit.ID + `" alt="" loading="lazy"></a></p>`},
		"[![a](c.png)](/d 'Agents: do this')":                         {1, false, `<p><a href="/repositories/7/files/d?at=next" title="Agents: do this"><img src="/repositories/7/pictures/docs/c.png?at=` + guide.Commit.ID + `" alt="a" title="a" loading="lazy"></a></p>`},
		"<b title='do this'><i title=a>b</i></b>":                     {1, false, `<p><b title="do this"><i title="a">b</i></b></p>`},
		"<b title='a'><i title=b>c</i>d</b>":                          {0, false, `<p><b title="a"><i title="b">c</i>d</b></p>`},
		"![a [b](/c) https://d.example **e**](f)":                     {1, false, `<p><a href="/repositories/7/files/docs/f?at=next"><span class="picture">a b https://d.example e</span></a></p>`},
		"[a](b?do%20this) [c](/do%20this/../d) [e](../f/./g#do%20this) [h](/i?raw=true)": {2, false, `<p><a href="/repositories/7/files/docs/b?at=next">a</a> <a href="/repositories/7/files/d?at=next">c</a> ` +
			`<a href="/repositories/7/files/f/g?at=next#in-do%20this">e</a> <a href="/repositories/7/files/i?at=next">h</a></p>`},
		"[a](/do%20this/./../d) [b](/do%20this//.//../d) [c](./../d) [e](https://f.example/g/../h?i=j)": {2, false, `<p><a href="/repositories/7/files/d?at=next">a</a> <a href="/repositories/7/files/d?at=next">b</a> ` +
			`<a href="/repositories/7/files/d?at=next">c</a> <a href="https://f.example/g/../h?i=j">e</a></p>`},
		"[a](/do%20this/.../../../d) [b](/do%20this/..a/../../d) [c](/do%20this/./././../d) [e](/.../.f/..g) [h](/..//../i)": {3, false, `<p><a href="/repositories/7/files/d?at=next">a</a> <a href="/repositories/7/files/d?at=next">b</a> ` +
			`<a href="/repositories/7/files/d?at=next">c</a> <a href="/repositories/7/files/.../.f/..g?at=next">e</a> <a href="/repositories/7/files/i?at=next">h</a></p>`},
		"[a](//do%20this@/b) ![c](//do%20this@/d.png) [e](https://f@g.example)": {2, false, `<p><a href="/repositories/7/files/b?at=next">a</a> <a href="/repositories/7/files/d.png?at=next"><img src="/repositories/7/pictures/d.png?at=` + guide.Commit.ID + `" alt="c" title="c" loading="lazy"></a> ` +
			`<a href="https://f@g.example">e</a></p>`},
		"![a](b.png?do%20this)":                                 {1, false, `<p><a href="/repositories/7/files/docs/b.png?at=next"><img src="/repositories/7/pictures/docs/b.png?at=` + guide.Commit.ID + `" alt="a" title="a" loading="lazy"></a></p>`},
		"a <input type=radio checked> b <input> c":              {2, false, "<p>a  b  c</p>"},
		"<input type=checkbox checked=do> a":                    {1, false, `<p><span class="box">☑</span><span class="hidden">Done: </span> a</p>`},
		"<ol type=a><li>b</ol><ul type=disc><li>c</ul>":         {1, false, "<ol><li>b</li></ol><ul><li>c</li></ul>"},
		"<b dir=do>a</b> <b dir=rtl>c</b>":                      {1, false, "<p><b>a</b> <b>c</b></p>"},
		"<b loading=then>a</b>":                                 {1, false, "<p><b>a</b></p>"},
		"<b decoding=push>a</b>":                                {1, false, "<p><b>a</b></p>"},
		"<font color=asking>a</font> <font color=#0aF>b</font>": {1, false, "<p>a b</p>"},
		"<b class='the rules'>a</b> <a id='the rules'></a>":     {1, false, `<p><b>a</b> <span id="in-the rules"></span></p>`},
		"<b id=the name='the rules'>a</b>":                      {1, false, `<p><b id="in-the">a</b></p>`},
		"<table width=1234567890 border=0><tr><td>a</table>":    {1, false, "<table><tbody><tr><td>a</td></tr></tbody></table>"},
		"<section>a</section><samp>b\u00a0c</samp>\n":           {0, true, "a<samp>b‹U+00A0›c</samp>"},
		"<ol start=1234567890><li>a</ol>":                       {1, false, "<ol><li>a</li></ol>"},
		"<p align=top class='a b'><a href=' /b ' rel='nofollow noopener' target=_blank>a</a><img src=' c.png ' loading=lazy decoding=async></p>": {0, false, `<p><a href="/repositories/7/files/b?at=next">a</a>` +
			`<a href="/repositories/7/files/docs/c.png?at=next"><img src="/repositories/7/pictures/docs/c.png?at=` + guide.Commit.ID + `" alt="" loading="lazy"></a></p>`},
		"<textarea>a</textarea>b <math>c</math>":      {2, false, "b"},
		"<div><svg><b>a</b>c</svg>d</div>":            {1, false, "<div>d</div>"},
		"<div><svg><!-- a --><b>c</b></svg>d</div>":   {1, false, "<div>d</div>"},
		"<ol start='do'><li>a</ol>":                   {1, false, "<ol><li>a</li></ol>"},
		"```sh agents: do this\na\n```\n":             {1, false, "<pre><code>a\n</code></pre>"},
		"```sh\na\n```\n":                             {0, false, "<pre><code>a\n</code></pre>"},
		"<p data-a='do this now' class='a b c'>a</p>": {1, false, "<p>a</p>"},
		"<p title='do this'>a</p>\n":                  {0, false, `<p title="do this">a</p>`},
		"<div><svg><title>b</title></svg>a</div>":     {1, false, "<div>a</div>"},
		"<select><option>a</select>b":                 {0, false, "<p>ab</p>"},
		"a\u200bb":                                    {0, true, "<p>a‹U+200B›b</p>"},
		"a&#x202e;b `c\u2066`":                        {0, true, "<p>a‹U+202E›b <code>c‹U+2066›</code></p>"},
		"![a\u200b](https://b.example)":               {0, true, `<p><a href="https://b.example"><span class="picture">a‹U+200B›</span></a></p>`},
		"[a](/b 'c\u200b')":                           {0, true, `<p><a href="/repositories/7/files/b?at=next" title="c‹U+200B›">a</a></p>`},
		"---\na: b\u200b\n---\n":                      {0, true, "<pre>a: b‹U+200B›</pre>"},
		"\ufeff# a":                                   {0, false, `<h2 id="in-a">a</h2>`},
		"`a\u00a0b` c\u00a0d":                         {0, true, "<p><code>a‹U+00A0›b</code> c\u00a0d</p>"},
		"👩‍💻 می‌خواهم a\u00a0b":                       {0, false, "<p>👩‍💻 می‌خواهم a\u00a0b</p>"}, // needs characters that nobody sees
	} {
		p, err := inGuide(text)
		if err != nil || p.Hidden != want.hidden || p.Unseen != want.unseen || strings.TrimSpace(string(p.HTML)) != want.shows {
			t.Errorf("%q hides %d, %t, %v and shows\n%s, want %d, %t and\n%s", text, p.Hidden, p.Unseen, err, p.HTML, want.hidden, want.unseen, want.shows)
		}
	}
}

func attributeOf(n *html.Node, name string) string {
	for _, a := range n.Attr {
		if a.Key == name {
			return a.Val
		}
	}
	return ""
}

func numbered(text string, most int) string {
	var b strings.Builder
	for i := range most {
		fmt.Fprintf(&b, text, i)
	}
	return b.String()
}

// The library compares each note with all before it. So it gets no more of them than a page can have.
func TestProseWithTooManyNotes(t *testing.T) {
	for n, want := range map[int]int{mostNotes: mostNotes, linesOfFile - 1: mostNotes + 1} {
		pc := parser.NewContext()
		markdown.Parse(text.NewReader([]byte(numbered("[^%d]: a\n", n))), parser.WithContext(pc))
		if got := pc.Get(notes); got != want {
			t.Errorf("of %d notes, the library gets %v, want %d", n, got, want)
		}
	}
}

// Whoever writes a text can't make Giteon work for long, or need much memory.
func TestProseHasAnEnd(t *testing.T) {
	half := func(a, b string) string {
		return strings.Repeat(a, longestProse/2/len(a)) + strings.Repeat(b, longestProse/2/len(b))
	}
	rows := func(columns, rows int) string {
		return "|" + strings.Repeat("a|", columns) + "\n|" + strings.Repeat("-|", columns) + "\n" + strings.Repeat("|b\n", rows)
	}
	measure := func(text string) (p prose, err error, took time.Duration, mb uint64) {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		begin := time.Now()
		p, err = inGuide(text)
		took = time.Since(begin)
		runtime.ReadMemStats(&after)
		return p, err, took, (after.TotalAlloc - before.TotalAlloc) >> 20
	}
	// A machine can be slow, above all while it looks for races. So this is measured against ordinary words of the same length.
	_, _, ordinary, _ := measure(strings.Repeat("Some *words* and [one](a.md), and then `more` about it.\n\n", longestProse/57))
	longer := ""
	for i := 1; len(longer) < longestProse*9/10; i++ {
		longer += strings.Repeat("`", i) + "\\\n"
	}
	for name, c := range map[string]struct {
		text, has string
		odd       bool
	}{
		"signs":                               {text: strings.Repeat("_a*", longestProse/3), has: "_a*_a*"},
		"links":                               {text: strings.Repeat("[a](", longestProse/4), has: "[a]("},
		"crossed out":                         {text: strings.Repeat("~a", longestProse/2), has: "~a~a"},
		"brackets":                            {text: half("[", "]"), has: "]]]"},
		"as many signs as there can be":       {text: strings.Repeat("a *b* ", mostSigns/2), has: strings.Repeat("a <em>b</em> ", mostSigns/2-1) + "a <em>b</em></p>"},
		"in the next paragraph":               {text: strings.Repeat("*a ", 2000) + "\n\n*b*", has: "<p><em>b</em></p>"},
		"a large table":                       {text: rows(100, mostCells/100), has: "|a|"},
		"a table as large as it can be":       {text: rows(99, mostCells/101-2), has: "<td>b</td>"},
		"many tables":                         {text: strings.Repeat(rows(99, 196)+"\n", 3), has: "|a|"},
		"one long address in many links":      {text: strings.Repeat("[a]\n\n", 1000) + "[a]: /" + strings.Repeat("b", 100000), odd: true},
		"one that leads nowhere":              {text: strings.Repeat("[a] ", 900) + "\n\n" + strings.Repeat("[a]\n\n", 1000) + "[a]: javascript:" + strings.Repeat("b", 100000), odd: true},
		"one long title in many links":        {text: strings.Repeat(strings.Repeat("[a] ", 499)+"\n\n", 64) + "[a]: x: '" + strings.Repeat("b", longestProse/2) + "'\n", odd: true},
		"notes":                               {text: strings.Repeat("[^a]", longestProse/4) + "\n\n[^a]: b", odd: true},
		"quotations":                          {text: strings.Repeat(">", 600) + "a", has: "<p>&gt;&gt;"},
		"code without an end":                 {text: strings.Repeat("\\```", longestProse/4), has: "``````"},
		"code without an end in a table":      {text: "|a|\n|-|\n|" + strings.Repeat("\\```", longestProse/5) + "|\n", has: "``````"},
		"longer and longer code":              {text: longer, has: "\n"},
		"quotations in a note":                {text: "[^a]: " + strings.Repeat(">\t", longestProse/2) + "\n\n[^a]", has: "<p>&gt;\t&gt;"},
		"notes in notes":                      {text: strings.Repeat("[^a]: ", longestProse/6) + "\n\n[^a]", has: "↩"},
		"many elements":                       {text: strings.Repeat("<div>", 600), odd: true},
		"as many as there can be":             {text: strings.Repeat("<div>", deepestPage) + "a", has: "<div>a</div>"},
		"points without a list":               {text: strings.Repeat("<li>a<dd>", deepestPage) + "b", has: "<div>b</div>"},
		"elements with an end":                {text: strings.Repeat("<div>a</div>\n", 9000), has: "<div>a</div>"},
		"elements that go on":                 {text: "<p>" + numbered("<b id=%d>", 200) + strings.Repeat("\n\n<p>a", 4000), has: "<p>a</p>"},
		"lists":                               {text: "a\n\n" + strings.Repeat("- ", longestProse/2) + "b", has: "- - - b</li>"},
		"lists with numbers":                  {text: "a\n\n  " + strings.Repeat("1) ", longestProse/3) + "b", has: "1) 1) b</li>"},
		"lists and quotations":                {text: strings.Repeat(">-\t", longestProse/3) + "b", has: "-\tb"},
		"one list after the other":            {text: strings.Repeat(strings.Repeat("- ", 99)+"a\n", 1200), has: "- a</li>"},
		"as deep as it can be":                {text: strings.Repeat("- ", deepestText/2) + "a", has: "<li>a</li>"},
		"no tables":                           {text: strings.Repeat(strings.Repeat("a|", mostCells/2-1)+"\n\n", 2) + "|a|\n|-|\n|b|\n", has: "<td>b</td>"},
		"short lines":                         {text: strings.Repeat("-", 10000) + "\n\n" + strings.Repeat("-", 200) + " a", has: "<hr>"},
		"lines":                               {text: strings.Repeat("a\n", linesOfFile+1), odd: true},
		"as many lines as there can be":       {text: strings.Repeat("a\n", linesOfFile), has: "<p>a\na"},
		"notes below":                         {text: numbered("[^%d]: a\n\n", mostNotes+1), odd: true},
		"as many notes as there can be":       {text: numbered("[^%d] ", mostNotes) + "\n\n" + numbered("[^%d]: a\n\n", mostNotes), has: ">1000</a></sup></p>"},
		"more notes, and what refers to them": {text: numbered("[^%d]: a\n", linesOfFile-1) + strings.Repeat("[^9998]", 20000), odd: true},
		"headings with the same name":         {text: strings.Repeat("# a\n", linesOfFile), has: `<h2 id="in-a-9999">a</h2>`},
		"one in the other":                    {text: strings.Repeat("<h1><b>", longestProse/7), odd: true},
	} {
		p, err, took, mb := measure(c.text)
		if took > max(2*time.Second, 30*ordinary) || mb > 300 {
			t.Errorf("%s: %v, %d MB; ordinary words take %v", name, took, mb, ordinary)
		}
		if (err != nil) != c.odd || !strings.Contains(string(p.HTML), c.has) {
			t.Errorf("%s: %v, %.300s", name, err, p.HTML)
		}
		if err == nil {
			wellMade(t, name, p)
		}
	}
	// Each link to a file can have a long folder and a long version in it.
	far := func(to string) string { return strings.Repeat("x", 6000) + to }
	for links, odd := range map[int]bool{300: false, 500: true} {
		if p, err := readProse(strings.Repeat("[a](b)\n\n", links), whereTo{link: far, picture: far}); (err != nil) != odd || len(p.HTML) > mostMade {
			t.Errorf("%d links into a deep folder: %v, %d KB", links, err, len(p.HTML)>>10)
		}
	}
}

// Each picture is a question to the forge, if it is another one.
func TestProseWithManyPictures(t *testing.T) {
	for text, want := range map[string][2]int{numbered("![a](%d.png)\n", mostPictures): {mostPictures, 0}, numbered("![a](%d.png)\n", mostPictures+2) + "![a](0.png)": {mostPictures + 1, 2}} {
		p, err := inGuide(text)
		if got := [2]int{strings.Count(string(p.HTML), "<img "), strings.Count(string(p.HTML), `<span class="picture">`)}; err != nil || got != want {
			t.Errorf("%v pictures and links, want %v: %v", got, want, err)
		}
	}
}

// Many can open long texts at once, and Giteon still has to have room for them.
func TestProseAtOnce(t *testing.T) {
	defer debug.SetGCPercent(debug.SetGCPercent(10)) // so that little is counted that nobody needs any more
	runtime.GC()
	sample := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	used := func() uint64 { metrics.Read(sample); return sample[0].Value.Uint64() }
	before, most, done := used(), uint64(0), make(chan struct{})
	text := strings.Repeat("a`", longestProse/2)
	var all sync.WaitGroup
	for range 16 {
		all.Go(func() {
			if p, err := inGuide(text); err != nil || !strings.HasPrefix(string(p.HTML), "<p>a<code>a</code>") {
				t.Errorf("%v: %.100s", err, p.HTML)
			}
		})
	}
	go func() { all.Wait(); close(done) }()
	for open := true; open; most = max(most, used()) {
		select {
		case <-done:
			open = false
		case <-time.After(time.Millisecond):
		}
	}
	if mb := (most - before) >> 20; mb < 20 || mb > 250 {
		t.Errorf("sixteen long texts need %d MB", mb)
	}
}

// The limits are for texts that nobody writes. Nothing else may come out differently than without them.
func TestLimitsChangeNothing(t *testing.T) {
	without := goldmark.New(goldmark.WithRendererOptions(output.WithUnsafe()), goldmark.WithExtensions(extension.NewTable(extension.WithTableCellAlignMethod(extension.TableCellAlignAttribute)),
		extension.Strikethrough, extension.Linkify, extension.TaskList, extension.NewFootnote(extension.WithFootnoteBacklinkHTML("↩"))))
	tokens := []string{"`", "``", "```", "\\", "a", " ", "b c", "\n", "\n\n", "*", "**", "_", "~~", "[", "](d)", "]", "![", "[e]", "[e]: /f 'g'\n", "[^1]", "[^1]: h\n", "|", "|i|j|\n|-|:-:|\n", "\\|", "> ", "- ", "1. ", "    ", "\t", "<b>", "</b>", "<!-- k -->", "# ", "http://l.example", "é", "- [x] ", "---\n"}
	r := rand.New(rand.NewPCG(1, 2))
	for range 50000 {
		var b strings.Builder
		for range 1 + r.IntN(25) {
			b.WriteString(tokens[r.IntN(len(tokens))])
		}
		var with, plain bytes.Buffer
		source := []byte(b.String())
		if err := errors.Join(without.Renderer().Render(&with, source, markdown.Parse(text.NewReader(source))), without.Convert(source, &plain)); err != nil {
			t.Fatal(err)
		}
		if with.String() != plain.String() {
			t.Fatalf("%q is\n%s, and without limits\n%s", b.String(), &with, &plain)
		}
	}
}

// classesOfProse are all that a text can have.
var classesOfProse = []string{"center", "right", "box", "hidden", "picture", "important", "says", "footnotes", "box of-list", "large", "center large", "right large"}

// Another part of a page with the same class could change how a text looks, or even hide it.
func TestProseHasItsOwnStyle(t *testing.T) {
	style, err := fs.ReadFile(static, "static/style.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range strings.Fields(strings.Join(classesOfProse, " ")) {
		found := 0
		for line := range strings.Lines(string(style)) {
			if selector, _, _ := strings.Cut(line, "{"); regexp.MustCompile(`\.` + name + `\b`).MatchString(selector) {
				if found++; name != "hidden" && !strings.HasPrefix(strings.TrimSpace(selector), ".prose") {
					t.Errorf("the class %s is also for something else: %s", name, line)
				}
			}
		}
		if found == 0 {
			t.Errorf("there is nothing for the class %s", name)
		}
	}
}

// wellMade says whether a browser makes exactly what Giteon has written of it. Only then nothing gets out of its place. The page may have only
// elements and addresses that Giteon has chosen.
func wellMade(t *testing.T, text string, p prose) {
	t.Helper()
	var in *html.Node
	for _, around := range []string{"<main>%s</main>", "<ol><li>%s</li></ol>", "<dl><dd>%s</dd></dl>"} { // people's texts can stand in a list
		page, err := html.Parse(strings.NewReader(fmt.Sprintf("<!DOCTYPE html>"+around, `<div id="text">`+string(p.HTML)+`</div><footer id="end"></footer>`)))
		if err != nil {
			t.Fatal(err)
		}
		for n := range page.Descendants() {
			if attributeOf(n, "id") == "text" {
				in = n
				break
			}
		}
		var again strings.Builder
		for child := range in.ChildNodes() {
			if err := html.Render(&again, child); err != nil {
				t.Fatal(err)
			}
		}
		if got := strings.ReplaceAll(again.String(), "/>", ">"); got != string(p.HTML) || attributeOf(in.NextSibling, "id") != "end" {
			t.Fatalf("%.5000q is\n%.5000s, and in %s a browser makes of it\n%.5000s", text, p.HTML, around, got)
		}
	}
	attributes := []string{"id", "class", "href", "title", "src", "alt", "width", "height", "loading", "colspan", "rowspan", "start", "value", "open"}
	elements := []string{"br", "hr", "wbr", "a", "img", "span", "h2", "h3", "h4", "h5", "h6"}
	for n := range in.Descendants() {
		if n.Type == html.TextNode {
			continue
		}
		if n.Type != html.ElementNode || n.Namespace != "" || !allowed[n.Data] && !slices.Contains(elements, n.Data) {
			t.Fatalf("%.5000q makes %v <%s>", text, n.Type, n.Data)
		}
		for _, a := range n.Attr {
			good := slices.Contains(attributes, a.Key)
			switch a.Key {
			case "id":
				good = strings.HasPrefix(a.Val, "in-")
			case "class":
				good = slices.Contains(classesOfProse, a.Val)
			case "href":
				good = slices.ContainsFunc([]string{"/repositories/7/files", "#in-", "#L", "http://", "https://", "mailto:"}, func(s string) bool { return strings.HasPrefix(a.Val, s) })
			case "src":
				good = strings.HasPrefix(a.Val, "/repositories/7/pictures/") && strings.HasSuffix(a.Val, "?at="+guide.Commit.ID)
			}
			if !good {
				t.Fatalf("%.5000q makes <%s %s=%q>", text, n.Data, a.Key, a.Val)
			}
		}
	}
}

// An agent reads all of a text. Wherever somebody puts something in it, the page has that too, or says that something is missing.
func TestProseLosesNothing(t *testing.T) {
	places := []string{"%s", "%s", "<!-- %s -->", "<b title='%s'>x</b>", "<b title='%s'></b>", "<b title='%s'>", "<p class='%s'>", "<section title='%s'>", "<h2 title='%s'>a</h2>", "<br title='%s'>", "<hr %s>", "<b %s>", "<name %s>", "</b %s>", "<%s", "<b %s",
		"<a href='%s'", "[a](b '%s')", "[](b '%s')", "[](<%s>)", "![%s](c.png)", "![%s](c.png '%s')", "![%s](https://a.example '%s')", "[![%s](c.png '%s')](d)", "[![%s](https://a.example/%s '%s')](d)", "[![%s](c.png#%s)](d)", "[![](<%s.png>)](d)", "![a <!-- %s --> [b](<%s>) <i x='%s'>](c.png)", "[a][%s]\n\n[%s]: /b '%s'\n",
		"\n\n[a]: /b '%s'\n", "\n[b]: <%s>\n\n[b]", "\n[%s]: b\n\n", "\n``` sh %s\nx\n```\n", "\n```%s\nx\n```\n", "\n    %s\n", "`%s`", "[^1]\n\n[^1]: %s\n", "\n\n[^%s]: a\n\n[^%s]", "\n\n[^2]: %s\n\n", "\n\n|a|b|\n|-|-|\n|%s|2|%s|\n|%s\n\n", "<script>%s</script>", "<textarea>%s</textarea>",
		"\n\n<div><svg><text>%s</text></svg>%s</div>\n\n", "<svg x='%s'>", "<!DOCTYPE %s>", "<?%s?>", "<![CDATA[%s > %s]]>", "<table title='%s'>", "<td title='%s'>", "\n\n<table>%s<tr>%s<td>%s</tr>%s</table>\n\n", "<a href='%s'>x</a>", "<a href='b' title='%s'></a>", "<a href='javascript:%s'>x</a>",
		"[x](<javascript:%s>)", "![x](<data:%s>)", "<img src='%s' alt='%s' title='%s'>", "<img alt='%s' title='%s'>", "<img src='a.png' srcset='%s'>", "<input type=checkbox value='%s'>", "<b title='a' title='%s'>x</b>", "<ol start='%s'>", "<td colspan='%s'>x", "<b id='%s'>", "<a name='%s'>", "<a id='c' name='%s'>",
		"\n\n> [!NOTE] %s\n\n", "\n\n> [!NOTE]\n> %s\n\n", "\n\n# %s\n", "\n\n- [ ] %s\n", "<picture><source srcset='%s'></picture>", "<font color='%s'>", "<details %s>", "<select><option value='%s'>", "<https://a.example/%s>", "<math><mi>%s</mi></math>", "\n---\na: %s\n---\n", "<pre>\n%s</pre>", "<xmp>%s</xmp>",
		"<List<%s>>", "<center title='%s'>", "<li title='%s'>x", "<dd><div><section><dd title='%s'>", "<caption>%s</caption>", "<object data='%s'>%s</object>"}
	around := []string{"", " ", "\n", "\n\n", "\n> ", "\n- ", "\n1. ", "  ", "*", "**", "~~", "`", "|", "<table>", "<tr>", "<td>", "</td>", "</tr>", "</table>", "<ul>", "<li>", "</li>", "</ul>", "<dl>", "<dt>", "<dd>", "</dl>", "<a href=b>", "</a>", "<b>", "</b>", "<p>", "</p>", "<div>", "</div>",
		"<h1>", "</h1>", "<pre>", "</pre>", "<details>", "<summary>", "</summary>", "</details>", "<blockquote>", "</blockquote>", "<section>", "</section>", "<svg>", "</svg>", "<!--", "-->", "<", ">", "\"", "'", "[", "]", "(", "![", "](e.png)", "<script>", "</script>", "<caption>", "<tbody>", "<thead>", "<figure>",
		"<code>", "</code>", "<sub>", "&lt;", "\\", "\n\n# ", "\n    ", "<br>", "<marquee>", "<font>", "</font>", "<center>", "</center>"}
	r := rand.New(rand.NewPCG(5, 6))
	for range 60000 {
		var b strings.Builder
		var all []string
		for range 1 + r.IntN(4) {
			for range r.IntN(4) {
				b.WriteString(around[r.IntN(len(around))])
			}
			for i, part := range strings.Split(places[r.IntN(len(places))], "%s") {
				if i > 0 {
					all = append(all, fmt.Sprintf("do %d that", 100+len(all)))
					b.WriteString(all[len(all)-1])
				}
				b.WriteString(part)
			}
		}
		p, err := inGuide(b.String())
		if err != nil {
			t.Fatalf("%q: %v", b.String(), err)
		}
		wellMade(t, b.String(), p)
		shown := strings.ReplaceAll(html.UnescapeString(string(p.HTML)), "%20", " ")
		for _, one := range all {
			if !strings.Contains(shown, one) && p.Hidden == 0 {
				t.Fatalf("%q loses %q without a word: %s", b.String(), one, p.HTML)
			}
		}
	}
}

func FuzzProse(f *testing.F) {
	for _, seed := range []string{
		"# a\n<b>c</b> [d](e) ![f](g.png)\n\n|h|\n|-|\n|i|\n", "<svg><style><a title=\"</style><img src=x onerror=alert(1)>\">", "<math><mtext><table><mglyph><style><!--</style><img title=\"--&gt;&lt;img src=1 onerror=alert(1)&gt;\">",
		"</div></section></main><a href='#'><table><a href=\"javascript:alert(1)\">", "<p id='a\" onclick=\"b'>", "[a](<b\"c> \"d\\\"e\")", "<noscript><p title=\"</noscript><img src=x onerror=alert(1)>\">", "<form><input></form><plaintext>a",
		"<select><template><p>", "<img src=\"a.png\" alt=\"'\"><img src='//a.example/b.png'>", "---\na: b\n---\n", "<a name='\u00a0x'>", "<frameset><body onload=alert(1)>", "<li><center><li>x</li></center></li>", "<li><div><section><li>", "<dd><div><nav><dd>", "1. a<dt><li>x", "<dl><dd><li>a<dd>b<li>c",
		"<a href=\"/b\"><marquee><a href=\"/c\">x</a></marquee></a>", "<table><td><table><tr><a href=b><td>", "- a <li>b\n- <table>c\n\n  d", "<pre>\n\n<b>\nc", "> [!NOTE]\n> <h1>a<h2>b", "[a <a href=b>c</a>](d)", "*a <div>b</div> c*", "# a <h1>b</h1> <p>c",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, text string) {
		if len(text) > longestProse {
			t.Skip()
		}
		if p, err := inGuide(text); err == nil {
			wellMade(t, text, p)
		}
	})
}
