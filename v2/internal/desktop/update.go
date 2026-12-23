package desktop

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/netproxy"
	"nextshell.dev/v2/internal/appui"
)

// releasesAPI lists every release, newest first. Not /latest: that stays a 1.x one (see PACKAGING.md).
// Tests replace it.
var releasesAPI = "https://api.github.com/repos/HynoR/NextShell/releases"

const (
	updateTimeout  = 20 * time.Second
	releasesOnPage = 100 // GitHub's most
	releasePages   = 5
	releasesBody   = 16 << 20 // of one page, which is some 1.5 MiB
)

// CheckUpdate runs outside launch: the system's proxy lookup may outlast the timeout, and quitting does not
// wait for it. It touches nothing but the event queue, which takes no more once the platform is closed.
func (p *Platform) CheckUpdate(current string) {
	url := releasesAPI
	go func() {
		ctx, cancel := context.WithTimeout(p.ctx, updateTimeout)
		defer cancel()
		r := appui.UpdateResult{}
		v, e := newerRelease(ctx, &http.Client{Transport: netproxy.Transport()}, url, current)
		if e != nil {
			r.Err = e.Error()
		} else {
			r.Version = v
		}
		p.emit(appui.Event{Update: &r})
	}()
}

// newerRelease is the newest 2.x release after current, "" when there is none. Prereleases count only for a
// current that is one. Its errors are for the user; the request says nothing about them or their version.
func newerRelease(ctx context.Context, client *http.Client, url, current string) (string, error) {
	now, ok := parseVersion(current)
	if !ok {
		return "", errors.New("无法识别当前版本号")
	}
	for page := 1; page <= releasePages; page++ {
		list, e := releasePage(ctx, client, fmt.Sprintf("%s?per_page=%d&page=%d", url, releasesOnPage, page))
		if e != nil {
			return "", e
		}
		best, name := release{}, ""
		for _, r := range list {
			tag, isTag := strings.CutPrefix(r.Tag, "v")
			v, ok := parseVersion(tag)
			if !isTag || !ok || r.Draft || (now.pre == "" && (v.pre != "" || r.Prerelease)) {
				continue
			}
			if name == "" || v.compare(best) > 0 {
				best, name = v, tag
			}
		}
		if name != "" { // later pages are older
			if best.compare(now) > 0 {
				return name, nil
			}
			return "", nil
		}
		if len(list) < releasesOnPage {
			return "", nil
		}
	}
	return "", errors.New("没有找到 2.x 的发布")
}

type releaseEntry struct {
	Tag        string `json:"tag_name"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
}

func releasePage(ctx context.Context, client *http.Client, url string) ([]releaseEntry, error) {
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if e != nil {
		return nil, e
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "NextShell-UpdateChecker") // as 1.x; GitHub requires one
	resp, e := client.Do(req)
	if e != nil {
		return nil, unreachable(ctx)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusForbidden, http.StatusTooManyRequests:
		return nil, errors.New("GitHub 限制了访问次数，请稍后再试")
	default:
		return nil, fmt.Errorf("GitHub 返回错误 %d", resp.StatusCode)
	}
	b, e := io.ReadAll(io.LimitReader(resp.Body, releasesBody+1))
	if e != nil {
		return nil, unreachable(ctx)
	}
	var list []releaseEntry
	if len(b) > releasesBody || json.Unmarshal(b, &list) != nil {
		return nil, errors.New("无法识别 GitHub 返回的内容")
	}
	return list, nil
}

func unreachable(ctx context.Context) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return errors.New("连接 GitHub 超时")
	}
	return errors.New("无法连接 GitHub")
}

// release is a 2.x version; pre is "" for a final one.
type release struct {
	minor, patch int
	pre          string
	preN         int
}

// The forms our tags take. Anything else is no version of ours, so a tag that matches is safe in a URL.
var versionForm = regexp.MustCompile(`^2\.(0|[1-9]\d{0,5})\.(0|[1-9]\d{0,5})(?:-(alpha|beta|rc)\.?(0|[1-9]\d{0,5}))?$`)

func parseVersion(s string) (release, bool) {
	m := versionForm.FindStringSubmatch(s)
	if m == nil {
		return release{}, false
	}
	n := func(s string) int { i, _ := strconv.Atoi(s); return i }
	return release{n(m[1]), n(m[2]), m[3], n(m[4])}, true
}

// compare orders as semver does, but takes the number in "rc10" as one: strict semver puts it before "rc9".
func (r release) compare(o release) int {
	final := func(r release) int {
		if r.pre == "" {
			return 1
		}
		return 0
	}
	return cmp.Or(cmp.Compare(r.minor, o.minor), cmp.Compare(r.patch, o.patch), cmp.Compare(final(r), final(o)),
		cmp.Compare(r.pre, o.pre), cmp.Compare(r.preN, o.preN))
}
