package main

import "testing"

func TestNoticeBodyIsNoMarkupOnLinux(t *testing.T) {
	const text = `<a href="https://x.example">a</a> && <b>b</b> &lt;`
	const want = `&lt;a href="https://x.example"&gt;a&lt;/a&gt; &amp;&amp; &lt;b&gt;b&lt;/b&gt; &amp;lt;`
	if got := noticeBody("linux", text); got != want {
		t.Fatal(got)
	}
	for _, goos := range []string{"darwin", "windows"} {
		if got := noticeBody(goos, text); got != text {
			t.Fatal(goos, got)
		}
	}
}
