package desktop

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"nextshell.dev/v2/internal/appui"
)

func TestVersionOrder(t *testing.T) {
	order := []string{"2.0.0-alpha1", "2.0.0-beta2", "2.0.0-rc9", "2.0.0-rc10", "2.0.0", "2.0.1-rc1", "2.0.1", "2.0.10", "2.1.0-rc1", "2.1.0"}
	for i, a := range order {
		for j, b := range order {
			x, ok := parseVersion(a)
			y, ok2 := parseVersion(b)
			if want := min(1, max(-1, i-j)); !ok || !ok2 || x.compare(y) != want {
				t.Fatal(a, b, ok, ok2, x.compare(y), want)
			}
		}
	}
	for _, s := range []string{"", "v2.0.0", "0.4.1", "3.0.0", "2.0", "2.0.0-rc", "2.0.0-rc1/../x", "2.0.0-rc1\n", "2.00.0", "2.0.0+1", "2.0.99999999999999999999"} {
		if _, ok := parseVersion(s); ok {
			t.Fatalf("%q is no version of ours", s)
		}
	}
}

// releasesServer serves pages as the releases list and counts the requests it got.
func releasesServer(t *testing.T, pages ...[]releaseEntry) (url string, seen *[]*http.Request) {
	seen = new([]*http.Request)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*seen = append(*seen, r)
		list := []releaseEntry{}
		if n := len(*seen); n <= len(pages) {
			list = pages[n-1]
		}
		json.NewEncoder(w).Encode(list)
	}))
	t.Cleanup(s.Close)
	return s.URL, seen
}

func tags(names ...string) (out []releaseEntry) {
	for _, n := range names {
		out = append(out, releaseEntry{Tag: n, Prerelease: strings.Contains(n, "-")})
	}
	return out
}

func TestNewerReleaseTakesTwoDotXOnly(t *testing.T) {
	list := append(tags("v0.9.0", "v3.0.0", "2.9.0", "v2.0.0-rc9", "v2.0.0-rc10", "v2.x"), releaseEntry{Tag: "v2.8.0", Draft: true})
	stable := append(tags("v2.1.0-rc1", "v2.0.1", "v2.0.0"), releaseEntry{Tag: "v2.2.0", Prerelease: true})
	for _, c := range []struct {
		list          []releaseEntry
		current, want string
	}{
		{list, "2.0.0-rc9", "2.0.0-rc10"},
		{list, "2.0.0-rc10", ""},
		{list, "2.0.0", ""},
		{stable, "2.0.0", "2.0.1"}, // a final release is offered no prerelease
		{stable, "2.0.1", ""},
		{stable, "2.0.0-rc10", "2.2.0"},
		{tags("v2.0.0", "v2.0.0-rc11"), "2.0.0-rc10", "2.0.0"},
		{nil, "2.0.0", ""},
	} {
		url, _ := releasesServer(t, c.list)
		if got, e := newerRelease(context.Background(), http.DefaultClient, url, c.current); e != nil || got != c.want {
			t.Fatal(c.current, got, c.want, e)
		}
	}
}

func TestNewerReleaseReadsOnOnlyPastFullPagesWithout2x(t *testing.T) {
	old := tags(slices.Repeat([]string{"v0.4.0"}, releasesOnPage)...)
	ctx := context.Background()
	url, seen := releasesServer(t, old, tags("v2.0.1"), tags("v2.0.2"))
	if got, e := newerRelease(ctx, http.DefaultClient, url, "2.0.0"); e != nil || got != "2.0.1" || len(*seen) != 2 {
		t.Fatal(got, e, len(*seen))
	}
	if q := (*seen)[1].URL.RawQuery; q != "per_page=100&page=2" {
		t.Fatal(q)
	}
	for _, r := range *seen { // nothing about the user or the version they run
		if r.Method != http.MethodGet || r.UserAgent() != "NextShell-UpdateChecker" || strings.Contains(r.URL.String(), "2.0.0") {
			t.Fatal(r.Method, r.URL, r.Header)
		}
	}
	url, seen = releasesServer(t, old, old, old, old, old, old, old)
	if _, e := newerRelease(ctx, http.DefaultClient, url, "2.0.0"); e == nil || len(*seen) != releasePages {
		t.Fatal("not bounded", e, len(*seen))
	}
}

func TestNewerReleaseFailuresAreWorded(t *testing.T) {
	status, body := 0, ""
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		w.Write([]byte(body))
	}))
	defer s.Close()
	for _, c := range []struct {
		status     int
		body, want string
	}{
		{403, "", "GitHub 限制了访问次数，请稍后再试"},
		{429, "", "GitHub 限制了访问次数，请稍后再试"},
		{502, "", "GitHub 返回错误 502"},
		{200, "<html>", "无法识别 GitHub 返回的内容"},
		{200, "[" + strings.Repeat(" ", releasesBody) + "]", "无法识别 GitHub 返回的内容"},
	} {
		status, body = c.status, c.body
		if _, e := newerRelease(context.Background(), http.DefaultClient, s.URL, "2.0.0"); e == nil || e.Error() != c.want {
			t.Fatal(c.status, e)
		}
	}
	expired, cancel := context.WithTimeout(context.Background(), 0)
	defer cancel()
	if _, e := newerRelease(expired, http.DefaultClient, s.URL, "2.0.0"); e == nil || e.Error() != "连接 GitHub 超时" {
		t.Fatal(e)
	}
	s.Close()
	if _, e := newerRelease(context.Background(), http.DefaultClient, s.URL, "2.0.0"); e == nil || e.Error() != "无法连接 GitHub" {
		t.Fatal(e)
	}
}

func TestCheckUpdateAnswersWithAnEvent(t *testing.T) {
	p, e := Open(":memory:")
	if e != nil {
		t.Fatal(e)
	}
	defer p.Shutdown()
	was := releasesAPI
	defer func() { releasesAPI = was }()
	releasesAPI, _ = releasesServer(t, tags("v2.0.0-rc10"))
	woken := make(chan struct{}, 16)
	p.SetWake(func() { woken <- struct{}{} })
	p.CheckUpdate("2.0.0-rc9")
	for {
		<-woken
		for _, ev := range p.Poll() {
			if ev.Update != nil {
				if *ev.Update != (appui.UpdateResult{Version: "2.0.0-rc10"}) {
					t.Fatal(*ev.Update)
				}
				return
			}
		}
	}
}
