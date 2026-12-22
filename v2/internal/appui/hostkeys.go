package appui

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/appui/kit"
	"nextshell.dev/v2/internal/model"
)

// The trusted host keys: a page of the connection manager, a table like its recycle bin, and the row of the
// settings that opens it.

type hostKeysState struct {
	list   ui.ListState
	filter string
	orphan bool            // only the keys without a saved host
	picked map[string]bool // by address; those the search or the filter hides are kept, but not acted on

	// all are the keys as of revision, read again when the platform's differs; err is why they could not be,
	// which is tried again after a while.
	all      []hostKeyRow
	loaded   bool
	revision uint64
	err      error
	failedAt time.Time
	// unmatched is set when the keys or the hosts changed, and orphans counts the keys without one.
	unmatched bool
	orphans   int
	// shown are the rows of all that the search and the filter leave, made for shownFor.
	shown    []hostKeyRow
	shownFor hostKeysQuery
}

// hostKeysRetry is how long keys that could not be read wait for the next try.
const hostKeysRetry = 5 * time.Second

type hostKeysQuery struct {
	filter string
	orphan bool
}

// hostKeyRow is a trusted key and the saved hosts at its address: by name, those in the recycle bin last.
type hostKeyRow struct {
	model.HostKey
	hosts, binned []string
	text          string // what the search looks in, in lower case
}

func (r hostKeyRow) orphan() bool { return len(r.hosts)+len(r.binned) == 0 }

// name is the first host, and how many share the address; tip names them.
func (r hostKeyRow) name() (name, tip string) {
	const most = 12 // names in the tooltip
	names := slices.Clone(r.hosts)
	for _, n := range r.binned {
		names = append(names, n+"（回收站）")
	}
	if len(names) == 0 {
		return "", ""
	}
	name = slices.Concat(r.hosts, r.binned)[0]
	if len(names) > 1 {
		name += fmt.Sprintf(" 等 %d 个", len(names))
	}
	if len(names) > most {
		names = append(names[:most], "…")
	}
	return name, strings.Join(names, "\n")
}

// readHostKeys reads the trusted keys if they changed since the last time: a connection made meanwhile, in any
// window, may have added one.
func (a *App) readHostKeys() {
	s := &a.hosts.keys
	revision := a.P.HostKeysRevision() // before the keys: one added in between is read in the next frame
	if s.loaded && s.revision == revision || s.err != nil && time.Since(s.failedAt) < hostKeysRetry {
		return
	}
	keys, e := a.P.HostKeys()
	if s.err = e; e != nil {
		s.failedAt = time.Now()
		return
	}
	s.loaded, s.revision, s.unmatched = true, revision, true
	s.all = make([]hostKeyRow, len(keys))
	picked := map[string]bool{}
	for i, k := range keys {
		s.all[i].HostKey = k
		if s.picked[k.Address] {
			picked[k.Address] = true
		}
	}
	s.picked = picked // a key that went and comes back is not picked
	slices.SortFunc(s.all, func(x, y hostKeyRow) int {
		return cmp.Or(naturalCompare(x.Address, y.Address), strings.Compare(x.Address, y.Address))
	})
}

// hostKeys are the rows to show, up to date with the keys, the hosts, the search and the filter.
func (a *App) hostKeys() []hostKeyRow {
	a.readHostKeys()
	s := &a.hosts.keys
	matched := s.unmatched
	if s.unmatched {
		s.unmatched, s.orphans = false, 0
		// A key is pinned under the address the host connects to; the hosts are sorted by name.
		live, binned := map[string][]string{}, map[string][]string{}
		for _, cc := range a.Data.Connections {
			if at := cc.Address(); cc.Deleted {
				binned[at] = append(binned[at], cc.Name)
			} else {
				live[at] = append(live[at], cc.Name)
			}
		}
		for i := range s.all {
			r := &s.all[i]
			r.hosts, r.binned = live[r.Address], binned[r.Address]
			r.text = strings.ToLower(strings.Join(slices.Concat(r.hosts, r.binned, []string{r.Address, r.Fingerprint}), "\n"))
			if r.orphan() {
				s.orphans++
			}
		}
	}
	q := hostKeysQuery{strings.ToLower(strings.TrimSpace(s.filter)), s.orphan}
	if q == s.shownFor && !matched {
		return s.shown
	}
	if q != s.shownFor {
		s.list.ScrollTo(0, ui.Start)
	}
	s.shownFor, s.shown = q, nil
	for _, r := range s.all {
		if (!q.orphan || r.orphan()) && strings.Contains(r.text, q.filter) {
			s.shown = append(s.shown, r)
		}
	}
	return s.shown
}

// hostKeysLink is the settings' row that opens the page: how many keys are trusted, or why that is unknown.
func (a *App) hostKeysLink(k *settingsCard) bool {
	a.readHostKeys()
	s := &a.hosts.keys
	return k.linkWith("管理主机密钥", func() {
		if s.err != nil {
			k.c.After(hostKeysRetry)
			ui.Text(k.c, "读取失败："+worded(s.err)).FontSize(kit.FontSmall).TextColor(k.c.Theme().Danger).SingleLine().MinWidth(0).Tooltip(s.err.Error())
			return
		}
		kit.Muted(k.c, fmt.Sprintf("已信任 %d 个", len(s.all))).SingleLine()
	})
}

// hostKeysToolbar is the page's toolbar, in the manager's title strip.
func (a *App) hostKeysToolbar(c *ui.Context) {
	shown := a.hostKeys()
	s := &a.hosts.keys
	if s.err != nil || len(s.all) == 0 {
		return
	}
	picked := func() (rows []hostKeyRow) {
		for _, r := range shown {
			if s.picked[r.Address] {
				rows = append(rows, r)
			}
		}
		return rows
	}
	all := len(shown) > 0 && len(picked()) == len(shown)
	if ui.Checkbox(c, &all, "").Label("全选").Disabled(len(shown) == 0).Changed() {
		for _, r := range shown {
			s.picked[r.Address] = all
		}
	}
	kit.Muted(c, fmt.Sprintf("共 %d 个", len(shown))).SingleLine().Shrink(0)
	search := kit.SearchKeys(c, ui.SearchField(c, &s.filter).Label("搜索主机密钥").Placeholder("搜索主机 / 地址 / 指纹").Width(260).MinWidth(120).Shrink(1))
	only := 0
	if s.orphan {
		only = 1
	}
	filter := ui.Segmented(c, &only, "全部", fmt.Sprintf("无对应主机 %d", s.orphans)).Label("筛选").Shrink(0)
	s.orphan = only == 1
	if search.Changed() || filter.Changed() {
		c.Invalidate() // the count and 全选 are already built, for the rows before
	}
	shown = a.hostKeys()
	ui.Spacer(c).Grow(1).Basis(0).MinWidth(120).FillHeight() // the window's drag handle, as on the hosts page
	if rows := picked(); len(rows) > 0 && kit.DangerSecondary(c, fmt.Sprintf("移除所选 %d 个", len(rows))).Shrink(0).Clicked() {
		a.forgetHostKeys(rows)
	}
}

// hostKeysPage is the table of the trusted host keys.
func (a *App) hostKeysPage(c *ui.Context) {
	t := c.Theme()
	rows := a.hostKeys()
	s := &a.hosts.keys
	ui.Column(c).Grow(1).FillWidth().MinHeight(0).Background(a.content(t)).Children(func() {
		switch {
		case s.err != nil:
			c.After(hostKeysRetry)
			kit.EmptyStateWith(c, "alert", "无法读取主机密钥", worded(s.err), nil)
			return
		case len(s.all) == 0:
			kit.EmptyStateWith(c, "trusted", "暂无主机密钥", "首次连接并信任的主机密钥将显示在此处", nil)
			return
		case len(rows) == 0 && s.shownFor.filter != "":
			kit.EmptyState(c, "没有匹配的主机密钥", "试试其他关键词")
			return
		case len(rows) == 0:
			kit.EmptyState(c, "没有无对应主机的密钥", "每个密钥的地址都有已保存的主机")
			return
		}
		s.list.Key = func(i int) any { return rows[i].Address }
		s.list.Label = func(i int) string { return rows[i].Address }
		cols := []ui.TableColumn{{ID: "pick", Width: 36, Fixed: true}, {Title: "主机"}, {Title: "地址", Width: 170}, {Title: "指纹"}, {ID: "actions", Width: 70, Align: ui.End, Fixed: true}}
		ui.Table(c.Key("hostkeys"), &s.list, cols, len(rows), func(row, col int) {
			r := rows[row]
			switch col {
			case 0:
				on := s.picked[r.Address]
				if ui.Checkbox(c, &on, "").Label("选择 " + r.Address).Changed() {
					s.picked[r.Address] = on
					c.Invalidate() // the toolbar's count is already built
				}
			case 1:
				name, tip := r.name()
				if name == "" {
					kit.Faint(c, "无对应主机", false)
					return
				}
				ui.Row(c).MinWidth(0).Gap(6).AlignItems(ui.Center).Children(func() {
					ui.Text(c, name).SingleLine().MinWidth(0).Tooltip(tip)
					if len(r.hosts) == 0 {
						kit.Faint(c, "回收站", false).Shrink(0)
					}
				})
			case 2:
				ui.Text(c, r.Address).Font("monospace").FontSize(kit.FontSmall).SingleLine().Tooltip(r.Address)
			case 3:
				kit.Faint(c, r.Fingerprint, false).Font("monospace").FontSize(kit.FontCaption).Tooltip(r.Fingerprint)
			default:
				if kit.DangerGhost(c, "移除").Label("移除 " + r.Address).Clicked() {
					a.forgetHostKeys([]hostKeyRow{r})
				}
			}
		}).Grow(1).FillWidth()
	})
}

// forgetHostKeys asks once, then removes the keys of rows.
func (a *App) forgetHostKeys(rows []hostKeyRow) {
	addresses := make([]string, len(rows))
	orphans := 0
	for i, r := range rows {
		addresses[i] = r.Address
		if r.orphan() {
			orphans++
		}
	}
	title, action := "移除主机密钥？", "移除"
	message := addresses[0] + "\n移除后，下次连接该主机时会重新询问是否信任。"
	done := "已移除 " + addresses[0] + " 的主机密钥"
	if orphans > 0 {
		message += "\n没有已保存的主机使用此地址，它可能来自快速连接。"
	}
	if n := len(rows); n > 1 {
		title, action = fmt.Sprintf("移除所选 %d 个主机密钥？", n), fmt.Sprintf("移除 %d 个主机密钥", n)
		message = "移除后，下次连接这些主机时会重新询问是否信任。"
		done = fmt.Sprintf("已移除 %d 个主机密钥", n)
		if orphans > 0 {
			message += fmt.Sprintf("\n其中 %d 个没有对应的已保存主机，可能来自快速连接。", orphans)
		}
	}
	a.confirmDanger(title, message, action, func() { a.report(a.P.ForgetHostKeys(addresses), done) })
}
