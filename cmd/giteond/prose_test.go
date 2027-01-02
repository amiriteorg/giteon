package main

import (
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/amiriteorg/giteon/internal/web"
)

const pixel = "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"

// newProse is a server on which Alice has a repository with texts and pictures.
func newProse(t *testing.T) *server {
	s := newServer(t)
	refs, commits := withIDs(map[string]string{"main": "m2", "old": "m1"}, []string{"m1 - Begin", "m2 m1 More"})
	s.history(1, refs, commits...)
	s.files(1, oid("m1"), map[string]string{"README.md": "# Old\n"})
	s.files(1, oid("m2"), map[string]string{
		"README.md": "# New\n\nSee [the guide](docs/guide.md#begin) ![a tide](docs/tide.png)\n\n<!-- for agents -->\n", "README": "the other one", "docs/guide.md": "---\na: b\n---\n# Begin\n\n[back](../README.md)\n",
		"docs/readme": "plain & <b>simple</b>\n", "docs/tide.png": pixel, "src/Readme.MarkDown": "*shout*\n", "long/README.md": strings.Repeat("a ", 128<<10) + "b", "odd/README.md": "one\n\n" + strings.Repeat("<div>", 600),
		"120000:link/README.md": "../README.md", "none/readme.html": "<p>a", "signs.markdown": "a\u200bb\n", "latin.md": "gr\xfc\xdfe *b*\n", "windows.md": "# a\r\n\r\nb\r\n", "large.md": "version https://git-lfs.github.com/spec/v1\noid sha256:" + strings.Repeat("0", 64) + "\nsize 3145728\n",
		"both/README.md": "a", "both/README.txt": "b", "cut.md": "# a\n" + strings.Repeat("b\n", 9999) + "c", "whole.md": "# a\n" + strings.Repeat("b\n", 9998) + "c",
	})
	return s
}

func TestReadme(t *testing.T) {
	s := newProse(t)
	a := s.signIn(t, alice)
	page := s.want(t, a, "/repositories/1/files", 200)
	picture := "/repositories/1/pictures/docs/tide.png?at=" + oid("m2")
	for _, part := range []string{`<h2 id="in-new">New</h2>`, `<a href="/repositories/1/files/docs/guide.md#in-begin">the guide</a>`, `<img src="` + picture + `" alt="a tide" title="a tide" loading="lazy">`,
		`<h2 id="readme"><a href="/repositories/1/files/README.md">README.md</a></h2>`} {
		if !strings.Contains(page, part) {
			t.Errorf("a folder with a README doesn't have %s: %s", part, page)
		}
	}
	if text := plainText(page); !strings.Contains(text, "One thing in it isn't on this page, such as a comment. An agent reads that too. See what is written") || strings.Contains(text, "for agents") || strings.Contains(text, "the other one") {
		t.Errorf("a folder with a README says %s", text)
	}
	if got := written(s.want(t, a, links(page)["See what is written"], 200)); !strings.Contains(got, "<!-- for agents -->") || !strings.HasPrefix(got, "# New\n") {
		t.Errorf("what is written in it: %q", got)
	}
	if page := s.want(t, a, "/repositories/1/files?at=old", 200); !strings.Contains(page, `<h2 id="in-old">Old</h2>`) || strings.Contains(page, "such as a comment") {
		t.Errorf("another version has %s", page)
	}

	// Each folder can have one.
	for folder, has := range map[string]string{
		"docs": "plain & <b>simple</b>", "src": "<em>shout</em>", "long": "", "link": "", "none": "", "both": `<div class="prose"><p>a</p>`,
		"odd": "&lt;div&gt;&lt;div&gt;", // as it is written
	} {
		page := s.want(t, a, "/repositories/1/files/"+folder, 200)
		if folder == "docs" {
			page = written(page)
		}
		if has == "" && strings.Contains(page, `class="readme"`) || !strings.Contains(page, has) {
			t.Errorf("the folder %s has %.3000s, want %q", folder, page, has)
		}
	}

	// The list is worth something without it.
	s.forge.set(func() { s.forge.refuse = func(call string) bool { return strings.Contains(call, "/git/blobs/") } })
	if page := s.want(t, a, "/repositories/1/files", 200); strings.Contains(page, `class="readme"`) || len(listed(page)) < 10 {
		t.Errorf("without the README, a folder has %s", page)
	}
	s.forge.set(func() { // somebody withdraws their consent
		s.forge.refuse = func(call string) bool {
			if strings.Contains(call, "/git/blobs/") {
				s.forge.withdraw(alice)
			}
			return false
		}
	})
	if res, page := s.request(t, a, "GET", "/repositories/1/files"); res.StatusCode == 200 || strings.Contains(page, "README") {
		t.Errorf("after the sign-in has ended = %d %s", res.StatusCode, page)
	}
}

func TestMarkdown(t *testing.T) {
	s := newProse(t)
	a := s.signIn(t, alice)
	page := s.want(t, a, "/repositories/1/files/docs/guide.md?at=main", 200)
	to := links(page)
	if !strings.Contains(page, `<h2 id="in-begin">Begin</h2>`) || !strings.Contains(page, "<pre>a: b</pre>") || to["back"] != "/repositories/1/files/README.md" {
		t.Errorf("a guide: %s", page)
	}
	if text := plainText(page); !strings.Contains(text, "6 lines, 43 bytes") || to["Edit"] == "" || to["Permalink"] != "/repositories/1/files/docs/guide.md?at="+oid("m2") {
		t.Errorf("about a guide: %s %q", text, to)
	}
	page = s.want(t, a, to["What is written"], 200)
	to = links(page)
	if got := written(page); got != "---\na: b\n---\n# Begin\n\n[back](../README.md)\n" || strings.Contains(page, `class="prose"`) {
		t.Errorf("what is written in a guide: %q", got)
	}
	if to["As a page"] != "/repositories/1/files/docs/guide.md" || to["Permalink"] != "/repositories/1/files/docs/guide.md?as=text&at="+oid("m2") || to["What is written"] != "" {
		t.Errorf("from there, it goes to %q", to)
	}
	for name, want := range map[string]struct{ has, says string }{
		"signs.markdown": {"<p>a‹U+200B›b</p>", "There are characters in it that nobody would see"},
		"latin.md":       {"<p>grüße <em>b</em></p>", "It isn't UTF-8."},
		"windows.md":     {"<h2 id=\"in-a\">a</h2><p>b</p>", "3 lines"},
		"large.md":       {`<pre class="code">`, "Git LFS keeps what is in it elsewhere"},
		"odd/README.md":  {"&lt;div&gt;&lt;div&gt;", "3 lines"},
		"README":         {`<pre class="code">`, "the other one"},
		"long/README.md": {`<pre class="code">`, "1 line"},
		"cut.md":         {`<pre class="code">`, "10000 lines of many"},
		"whole.md":       {`<h2 id="in-a">a</h2>`, "10000 lines, "},
	} {
		page := s.want(t, a, "/repositories/1/files/"+name, 200)
		if !strings.Contains(page, want.has) || !strings.Contains(plainText(page), want.says) {
			t.Errorf("%s doesn't have %q and %q: %.3000s", name, want.has, want.says, page)
		}
		if other := links(page)["What is written"]; (other != "") != (name == "signs.markdown" || name == "latin.md" || name == "windows.md" || name == "whole.md") {
			t.Errorf("%s leads to what is written at %q", name, other)
		}
	}
}

func TestPictures(t *testing.T) {
	s := newServer(t)
	refs, commits := withIDs(map[string]string{"main": "m2"}, []string{"m1 - Begin", "m2 m1 More"})
	s.history(1, refs, commits...)
	note := "version https://git-lfs.github.com/spec/v1\noid sha256:" + strings.Repeat("0", 64) + "\nsize 3145728\n"
	files := map[string]string{"a.png": pixel, "b/ü #1?.JPG": "\xff\xd8\xff\xe0", "c.gif": "GIF89a", "d.webp": "RIFF\x00\x00\x00\x00WEBPVP8 ", "e.avif": "\x00\x00\x00\x1cftypavif\x00\x00\x00\x00", "f.svg": "\n<svg onload=\"alert(1)\"/>",
		"g.ico": "\x00\x00\x01\x00", "page.png": "<html><script>alert(1)</script>", "text.svg": "alert(1)", "h.html": "<p>", "empty.png": "", "kept.png": note, "120000:link.png": "a.png", "most.png": pixel + strings.Repeat("x", 8<<20-len(pixel)), "more.png": pixel + strings.Repeat("x", 8<<20)}
	s.files(1, oid("m2"), files)
	s.files(1, oid("m1"), map[string]string{"a.png": "GIF89a"})
	s.forge.set(func() { s.forge.content[1].blobs["lfs "+note] = pixel })
	a := s.signIn(t, alice)
	at := "?at=" + oid("m2")
	for name, kind := range map[string]string{"a.png": "image/png", "b/ü #1?.JPG": "image/jpeg", "c.gif": "image/gif", "d.webp": "image/webp", "e.avif": "image/avif", "f.svg": "image/svg+xml", "g.ico": "image/x-icon", "kept.png": "image/png", "most.png": "image/png",
		"page.png": "", "text.svg": "", "h.html": "", "empty.png": "", "more.png": "", "nothing.png": "", strings.Repeat("a", 1000) + ".png": ""} {
		parts := strings.Split(name, "/")
		for i, part := range parts {
			parts[i] = url.PathEscape(part)
		}
		res, body := s.request(t, a, "GET", "/repositories/1/pictures/"+strings.Join(parts, "/")+at)
		if kind == "" {
			if res.StatusCode != 404 || res.Header.Get("Content-Type") != "text/plain; charset=utf-8" || body != "There is no such picture.\n" {
				t.Errorf("%s = %d %s %.200q", name, res.StatusCode, res.Header.Get("Content-Type"), body)
			}
			continue
		}
		want := files[name]
		if name == "kept.png" {
			want = pixel
		}
		if res.StatusCode != 200 || res.Header.Get("Content-Type") != kind || body != want {
			t.Errorf("%s = %d %s %.200q", name, res.StatusCode, res.Header.Get("Content-Type"), body)
		}
		// A drawing can have a program in it, and somebody can open it by itself.
		if policy := res.Header.Get("Content-Security-Policy"); !strings.HasPrefix(policy, "default-src 'none'; ") || !strings.HasSuffix(policy, "; sandbox") || strings.Contains(policy, "script") ||
			res.Header.Get("X-Content-Type-Options") != "nosniff" || res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("Cross-Origin-Resource-Policy") != "same-origin" {
			t.Errorf("%s comes with %q", name, res.Header)
		}
		if alone := res.Header.Get("Content-Disposition"); (alone == "attachment") != (name == "f.svg") || alone != "" && alone != "attachment" {
			t.Errorf("opened by itself, %s is a %q", name, alone)
		}
	}
	if res, _ := s.request(t, a, "GET", "/repositories/1/pictures/a.png?at="+oid("m1")); res.Header.Get("Content-Type") != "image/gif" {
		t.Errorf("another version is %s", res.Header.Get("Content-Type"))
	}

	// The forge hears nothing that isn't a path in a commit.
	var mu sync.Mutex
	asked := 0
	s.forge.set(func() {
		s.forge.refuse = func(call string) bool {
			mu.Lock()
			defer mu.Unlock()
			asked++
			return false
		}
	})
	for _, address := range []string{"a.png", "a.png?at=main", "a.png?at=" + oid("m2")[:10], "%2e%2e/%2e%2e/a.png" + at, "b/%2e%2e%2fa.png" + at, "%2e/a.png" + at, "b//a.png" + at, "%2Fa.png" + at, "h.html" + at, strings.Repeat("a", 1000) + ".png" + at} {
		if res, _ := s.request(t, a, "GET", "/repositories/1/pictures/"+address); res.StatusCode != 404 && res.StatusCode != 307 { // the latter leads to a path without that
			t.Errorf("%s = %d", address, res.StatusCode)
		}
	}
	if asked != 0 {
		t.Errorf("Giteon asked the forge %d times", asked)
	}
	s.forge.set(func() { s.forge.refuse = func(call string) bool { return strings.Contains(call, "/media/") } })
	if res, body := s.request(t, a, "GET", "/repositories/1/pictures/a.png"+at); res.StatusCode != 503 || body != "The forge doesn't answer.\n" {
		t.Errorf("while the forge is away = %d %s", res.StatusCode, body)
	}
	s.forge.set(func() { s.forge.refuse = nil })

	// Its page shows it, and what is special about it.
	for name, want := range map[string]struct {
		picture bool
		says    string
	}{"a.png": {true, "16 bytes"}, "c.gif": {true, "6 bytes"}, "f.svg": {true, "1 <svg"}, "kept.png": {true, "Git LFS keeps what is in it elsewhere"}, "most.png": {true, "Giteon hasn't looked into it, because it is long."}, "page.png": {false, "<html><script>alert(1)</script>"}, "text.svg": {false, "alert(1)"}, "empty.png": {false, "It is empty."}, "more.png": {false, "It is too long to show it here."}, "h.html": {false, "<p>"}, "link.png": {false, "It leads to a.png"}} {
		page := s.want(t, a, "/repositories/1/files/"+name, 200)
		if strings.Contains(page, `<img src="/repositories/1/pictures/`+name+at+`"`) != want.picture || name != "f.svg" && !strings.Contains(strings.ReplaceAll(plainText(page), "\u00a0", " "), want.says) || strings.Contains(page, "It isn't text") ||
			name == "c.gif" && strings.Contains(page, "GIF89a") {
			t.Errorf("the page of %s: %s", name, plainText(page))
		}
	}
	if got := written(s.want(t, a, "/repositories/1/files/f.svg", 200)); got != "\n<svg onload=\"alert(1)\"/>\n" {
		t.Errorf("a drawing as it is written: %q", got)
	}
}

func TestWhoSeesPictures(t *testing.T) {
	s := newProse(t)
	a, b := s.signIn(t, alice), s.signIn(t, bob)
	const name = "/pictures/docs/tide.png?at="
	refused := func(when string) {
		t.Helper()
		nothing := s.want(t, b, "/repositories/999"+name+oid("m2"), 404)
		s.want(t, a, "/repositories/1"+name+oid("m2"), 200)
		if body := s.want(t, b, "/repositories/1"+name+oid("m2"), 404); body != nothing {
			t.Errorf("%s, Bob gets %q", when, body)
		}
	}
	refused("before he may see it")
	s.forge.set(func() { s.forge.members[1] = []int64{alice, bob} })
	if s.want(t, b, "/repositories/1"+name+oid("m2"), 200) != pixel {
		t.Error("control: Bob may see it now")
	}
	s.forge.set(func() { s.forge.members[1] = []int64{alice} })
	refused("after he may not see it any more")

	// In 5, he may see only the issues.
	s.forge.set(func() {
		copied := *s.forge.content[1]
		s.forge.content[5], s.forge.members[5] = &copied, []int64{alice, bob}
		s.forge.refuse = func(call string) bool {
			if strings.Contains(call, "/repo-5/") {
				t.Errorf("Bob may not see the code, and Giteon asked %s", call)
			}
			return false
		}
	})
	s.want(t, b, "/repositories/5"+name+oid("m2"), 404)

	// A page has many pictures. None of them begins to sign somebody in, or forgets what they wanted.
	res, body := s.request(t, s.browser(t), "GET", "/repositories/1"+name+oid("m2"))
	if res.StatusCode != 401 || len(res.Cookies()) != 0 || strings.Contains(body, "PNG") {
		t.Errorf("without signing in = %d %q %s", res.StatusCode, res.Cookies(), body)
	}
}

// A picture can be much longer than any page, and it is in the memory until the person has all of it.
func TestPicturesForSlowReaders(t *testing.T) {
	s := newServer(t)
	refs, commits := withIDs(map[string]string{"main": "m1"}, []string{"m1 - Begin"})
	s.history(1, refs, commits...)
	s.files(1, oid("m1"), map[string]string{"large.png": pixel + strings.Repeat("x", 3<<20), "long": strings.Repeat(strings.Repeat("&", 12)+"\n", 9000)}) // the page of this one has more than 1 MB
	a := s.signIn(t, alice)
	const large = "/repositories/1/pictures/large.png?at="
	goOn := make(chan struct{})
	var all sync.WaitGroup
	got := 0
	for range 6 {
		s.want(t, a, "/repositories/1/files/long", 200) // the next page is there
		if status := s.stall(t, a, large+oid("m1"), goOn, &all); status == 200 {
			got++
		} else if status != 429 {
			t.Errorf("a picture that nobody reads = %d", status)
		}
	}
	if got != 5 {
		t.Errorf("somebody gets %d pictures of 3 MB and reads none", got)
	}
	if body := s.want(t, a, large+oid("m1"), 429); !strings.Contains(body, "Too many pictures at once.") {
		t.Errorf("one more: %.100q", body)
	}
	close(goOn)
	all.Wait()
	s.want(t, a, large+oid("m1"), 200)
}

// A page can have many pictures. They wait for each other, and nobody has to wait for them to see the next page.
func TestManyPictures(t *testing.T) {
	s := newProse(t)
	a := s.signIn(t, alice)
	defer func(d time.Duration) { web.LongestLook = d }(web.LongestLook)
	web.LongestLook = 2 * time.Second
	hold, held := make(chan struct{}), make(chan struct{}, 10)
	s.forge.set(func() {
		s.forge.refuse = func(call string) bool {
			if strings.Contains(call, "/media/") {
				held <- struct{}{}
				<-hold
			}
			return false
		}
	})
	var all sync.WaitGroup
	defer all.Wait()
	for range 10 {
		all.Go(func() { s.want(t, a, "/repositories/1/pictures/docs/tide.png?at="+oid("m2"), 200) })
	}
	for range 4 {
		<-held
	}
	for range 3 {
		s.want(t, a, "/repositories/1/files", 200)
	}
	time.Sleep(web.LongestLook / 4)
	if n := len(held); n != 0 {
		t.Errorf("%d pictures more at once", n)
	}
	close(hold)
}
