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

// connectRun is the hosts being connected to together. Pressing 连接全部 again meanwhile adds to it, so that
// one message sums it all up.
type connectRun struct {
	order     []string        // the hosts in the order of the tree, which their tabs get
	waiting   map[string]bool // those with no outcome yet
	tabs      map[string]int  // each session's place in order
	connected int
	failed    []string // the names of the hosts that failed, and why each did
	reasons   []string
	// touched is set once the user does something in the main window: from then on no new tab comes forward.
	touched bool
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
	return slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return live[id] || a.hosts.connecting[id] })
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
	if h.run == nil {
		h.run = &connectRun{waiting: map[string]bool{}, tabs: map[string]int{}}
	}
	for _, cc := range hosts {
		h.run.order = append(h.run.order, cc.ID) // one tried again has its last place: see place
		h.run.waiting[cc.ID] = true
		h.connecting[cc.ID] = true
		delete(h.failed, cc.ID)
	}
	a.remember(hostIDs(hosts[:min(len(hosts), manyRecent)]))
	a.P.ConnectMany(hosts)
	if a.view == managerWindow {
		a.raiseMain()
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

// expects reports whether host id still waits for its outcome in the run.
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

// settle takes host id, whose outcome is known, out of the run; after the last one the run ends, with a
// message if hosts failed.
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
		names[i] = clip(r.failed[i], 12)
	}
	title := fmt.Sprintf("已连接 %d 个主机，%d 个失败：%s", r.connected, len(r.failed), strings.Join(names, "、"))
	if len(r.failed) > named {
		title += " 等"
	}
	why := strings.Join(r.reasons[:min(len(r.reasons), told)], "\n")
	if len(r.reasons) > told { // 最近操作 has them all
		why += fmt.Sprintf("\n……共 %d 个", len(r.reasons))
	}
	a.failAs(title, why)
}

// failMany notes the failure of a host of the run, for its message.
func (a *App) failMany(e Event) {
	r := a.hosts.run
	reason, _ := a.failReason(e)
	a.logDetail(connectTitle(e.Host, reason), e.Message)
	r.failed = append(r.failed, e.Host)
	r.reasons = append(r.reasons, e.Host+"："+reason)
	a.settle(e.Failed)
}

// cancelMany gives up all hosts of the run that are not connected yet.
func (a *App) cancelMany() {
	for a.hosts.run != nil {
		for id := range a.hosts.run.waiting {
			a.cancelConnect(id)
			break
		}
	}
}

// manyWaiting is how many hosts of a run are not connected yet, and the label of what gives them all up.
func (a *App) manyWaiting() (int, string) {
	if a.hosts.run == nil {
		return 0, ""
	}
	n := len(a.hosts.run.waiting)
	return n, fmt.Sprintf("全部取消（%d 个）", n)
}

// cancelManyButton is the button that gives up all hosts of the run, where several wait. The questions of a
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
