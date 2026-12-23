package appui

import (
	"fmt"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/model"
)

const (
	// manyAsk is the most hosts 连接全部 opens without asking first.
	manyAsk = 10
	// manyRecent is how many hosts of a batch go on top of 最近连接: a folder of twenty would otherwise be all
	// that is left there.
	manyRecent = 5
)

// connectRun is the hosts being connected to and the ended tabs being reconnected together. Pressing 连接全部
// or 全部重新连接 again meanwhile adds to it, so that one message sums it all up.
type connectRun struct {
	order   []string        // the hosts in the order of the tree, which their tabs get
	waiting map[string]bool // the hosts, and the sessions of the tabs, with no outcome yet
	tabs    map[string]int  // each new session's place in order

	hosts, sessions        bool // whether it has any of the one and of the other
	connected, reconnected int
	failed                 []connectFailure
	// touched is set once the user does something in the main window: from then on no new tab comes forward.
	touched bool
}

// connectFailure is a host or tab of a run (see connectRun.waiting) that failed, and why.
type connectFailure struct{ id, name, reason string }

// retried forgets the failure of id, which is tried again, in the run or by itself: only how it ends counts.
func (r *connectRun) retried(id string) {
	if r != nil {
		r.failed = slices.DeleteFunc(r.failed, func(f connectFailure) bool { return f.id == id })
	}
}

// unconnected are the hosts of ids neither connected nor being connected to. One whose session has ended
// counts: it gets a new tab, as with 连接.
func (a *App) unconnected(ids []string) []string {
	live := map[string]bool{}
	for _, s := range a.Tabs {
		if !s.Local && !a.P.Exited(s.ID) {
			live[s.Connection.ID] = true
		}
	}
	return slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return live[id] || a.connectingTo(id) })
}

// connectItem is the item that connects to all of hosts still missing, first in its menu.
func (a *App) connectItem(m *ui.Menu, label string, hosts []string) {
	n := len(a.unconnected(hosts))
	label = fmt.Sprintf("%s（%d 个主机）", label, n)
	if n == 0 && len(hosts) > 0 {
		label = "已全部连接"
	}
	if m.Item(label).ID("connect").Disabled(n == 0).Chosen() {
		a.later(func() { a.connectMany(hosts) })
	}
	m.Separator()
}

// connectMany connects to the hosts of ids still missing, after a question when they are many.
func (a *App) connectMany(ids []string) {
	if n := len(a.unconnected(ids)); n > manyAsk {
		a.confirm(fmt.Sprintf("同时连接 %d 个主机？", n), "每个主机会各打开一个标签页。", "连接", func() { a.startMany(ids) })
		return
	}
	a.startMany(ids)
}

func (a *App) startMany(ids []string) {
	h := &a.hosts
	var hosts []model.Connection
	for _, id := range a.unconnected(ids) { // asked again: some may have connected behind the question
		if cc, ok := h.tree.hosts[id]; ok {
			hosts = append(hosts, cc)
		}
	}
	switch len(hosts) {
	case 0:
		return
	case 1:
		a.connect(hosts[0])
		return
	}
	if r := h.startRun(); !r.hosts {
		r.hosts, r.touched = true, false // what the user did while tabs were only reconnecting held no new tab back
	}
	for _, cc := range hosts {
		h.run.order = append(h.run.order, cc.ID) // one tried again has its last place: see place
		h.run.waiting[cc.ID] = true
		a.markConnecting(cc)
	}
	a.remember(hostIDs(hosts[:min(len(hosts), manyRecent)]))
	a.P.ConnectMany(hosts)
	if a.view == managerWindow {
		a.raiseMain()
	}
}

// startRun is the run under way, or a new one.
func (h *hostsState) startRun() *connectRun {
	if h.run == nil {
		h.run = &connectRun{waiting: map[string]bool{}, tabs: map[string]int{}}
	}
	return h.run
}

// ended are the SSH tabs whose session has ended and that are not reconnecting, the one that shows first.
func (a *App) ended() []*Session {
	var out []*Session
	for i, s := range a.Tabs {
		switch {
		case s.Local || a.tabs.reconnecting[s.ID] || !a.P.Exited(s.ID):
		case i == a.Active:
			out = slices.Insert(out, 0, s)
		default:
			out = append(out, s)
		}
	}
	return out
}

// endedLabel is how many tabs 全部重新连接 is for, and its label.
func (a *App) endedLabel() (int, string) {
	n := len(a.ended())
	return n, fmt.Sprintf("全部重新连接（%d 个）", n)
}

// reconnectAll reconnects every ended SSH tab in its place. It asks nothing: nothing runs in them any more.
func (a *App) reconnectAll() {
	tabs := a.ended()
	switch len(tabs) {
	case 0:
		return
	case 1:
		a.reconnect(tabs[0])
		return
	}
	r := a.hosts.startRun()
	r.sessions = true
	for _, s := range tabs {
		r.waiting[s.ID] = true
		a.markReconnecting(s)
	}
	a.P.ReconnectMany(tabs)
}

// reconnectAllButton follows the 重新连接 of ended session s where other tabs have ended too; fill is for a
// column.
func (a *App) reconnectAllButton(c *ui.Context, s *Session, fill bool) {
	if n, label := a.endedLabel(); n > 1 && !s.Local {
		b := ui.Button(c, label)
		if fill {
			b.FillWidth()
		}
		if b.Clicked() {
			a.later(a.reconnectAll)
		}
	}
}

// place is where host id stands in the run's order, -1 outside of it.
func (r *connectRun) place(id string) int {
	if r == nil {
		return -1
	}
	for i, o := range slices.Backward(r.order) {
		if o == id {
			return i
		}
	}
	return -1
}

// expects reports whether id, a host or the session of a tab, still waits for its outcome in the run.
func (r *connectRun) expects(id string) bool { return r != nil && r.waiting[id] }

// addMany gives session s of the run its tab, between those of the hosts before and after its own. The first
// of the run's tabs shows, as long as the user has not done anything else.
func (a *App) addMany(s *Session) {
	r := a.hosts.run
	a.placeTab(s, r.place(s.Connection.ID), r.tabs, r.touched)
	r.connected++
	a.settle(s.Connection.ID)
}

// placeTab puts session s among the tabs opened together, whose places are places: before the first of a
// later place. It shows if it is the first of them, unless the user has touched the window since.
func (a *App) placeTab(s *Session, place int, places map[string]int, touched bool) {
	at, first := len(a.Tabs), true
	for i, o := range slices.Backward(a.Tabs) {
		if n, ok := places[o.ID]; ok && n > place {
			at = i
		} else if ok {
			first = false
		}
	}
	none := a.current() == nil
	a.Tabs = slices.Insert(a.Tabs, at, s)
	if a.Active >= at {
		a.Active++
	}
	if none || first && !touched {
		a.Active = at
	}
	a.tabs.mru.Sync(a.tabKeys(), a.activeTabKey())
	places[s.ID] = place
}

// settle takes id (see expects), whose outcome is known, out of the run; after the last one the run ends, with
// a message if any failed.
func (a *App) settle(id string) {
	r := a.hosts.run
	if !r.expects(id) {
		return
	}
	delete(r.waiting, id)
	if len(r.waiting) > 0 {
		return
	}
	a.hosts.run = nil
	if len(r.failed) == 0 {
		return
	}
	const named, told = 3, 12
	names := make([]string, min(len(r.failed), named))
	for i := range names {
		names[i] = clip(r.failed[i].name, 12)
	}
	did := fmt.Sprintf("已连接 %d 个主机", r.connected)
	switch {
	case r.hosts && r.sessions:
		did += fmt.Sprintf("、重新连接 %d 个会话", r.reconnected)
	case r.sessions:
		did = fmt.Sprintf("已重新连接 %d 个会话", r.reconnected)
	}
	title := fmt.Sprintf("%s，%d 个失败：%s", did, len(r.failed), strings.Join(names, "、"))
	if len(r.failed) > named {
		title += " 等"
	}
	var why []string
	for _, f := range r.failed[:min(len(r.failed), told)] {
		why = append(why, f.name+"："+f.reason)
	}
	if len(r.failed) > told { // 最近操作 has them all
		why = append(why, fmt.Sprintf("……共 %d 个", len(r.failed)))
	}
	a.failAs(title, strings.Join(why, "\n"))
}

// failMany notes the failure of id, a host or a tab of the run, for its message. A tab goes by its title, as
// its host may have several.
func (a *App) failMany(e Event, id string) {
	r, name := a.hosts.run, e.Host
	if i := a.tabIndex(id); i >= 0 {
		name = a.tabTitle(a.Tabs[i])
	}
	reason, _ := a.failReason(e)
	a.logDetail(connectTitle(name, reason), e.Message)
	r.failed = append(r.failed, connectFailure{id, name, reason})
	a.settle(id)
}

// cancelMany gives up all of the run that is not connected yet.
func (a *App) cancelMany() {
	for a.hosts.run != nil {
		for id := range a.hosts.run.waiting {
			a.cancelConnect(id)
			break
		}
	}
}

// manyWaiting is how many hosts and tabs of a run are not connected yet, and the label of what gives them all up.
func (a *App) manyWaiting() (int, string) {
	if a.hosts.run == nil {
		return 0, ""
	}
	n := len(a.hosts.run.waiting)
	return n, fmt.Sprintf("全部取消（%d 个）", n)
}

// cancelManyButton is the button that gives up all of the run, where several wait. The questions of a
// run have it, as they cover the rest of the window, one after the other.
func (a *App) cancelManyButton(c *ui.Context) {
	if n, label := a.manyWaiting(); n > 1 {
		if ui.Button(c, label).Clicked() {
			a.later(a.cancelMany)
		}
	}
}

// trustManyButton is the button of a run's first-seen host key that trusts it and every other first-seen key
// of the run, where several wait. It is never the default: trusting is a click (the Enter rule).
func (a *App) trustManyButton(c *ui.Context) bool {
	n, _ := a.manyWaiting()
	return n > 1 && ui.Button(c, "全部信任").Tooltip("不再逐个询问，指纹变化的仍会询问").Clicked()
}
