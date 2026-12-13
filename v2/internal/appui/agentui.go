package appui

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/agent"
	"nextshell.dev/v2/internal/model"
)

// An agent works beside the user, so its actions must not interrupt: after one notice per run it never
// raises the window, switches tabs or takes the keyboard. The exception is session_focus, the
// explicit hand-over, which selects the tab and raises the window at most once a minute.
const (
	agentActiveFor = 2 * time.Minute
	raiseEvery     = 60 * time.Second
)

type agentUI struct {
	noticed    bool      // the one-time takeover notice has been shown
	lastAt     time.Time // last agent call that changed something
	lastRaise  time.Time // last time the window was raised for the agent
	badgedOpen int       // tabs opened by agents so far (for tests and the tooltip)
}

func (a *App) now() time.Time {
	if a.Clock != nil {
		return a.Clock()
	}
	return time.Now()
}

// raise brings the window forward; focus asks for the keyboard too, which only a hand-over does.
func (a *App) raise(focus bool) {
	a.agent.lastRaise = a.now()
	if a.RaiseWindow != nil {
		a.RaiseWindow(focus)
	}
}

// agentActed records an agent call and, the first time in a run, tells the user once.
func (a *App) agentActed(n *AgentNotice) {
	a.agent.lastAt = a.now()
	if n.Pending {
		// The agent waits for a decision: say so, passively (no raise, no tab switch, no keyboard), and say
		// what it asks. 去批准 opens the activity column and its agent section, where the card is; approving
		// stays there. A later request replaces this toast.
		title, desc := pendingToast(a.P.AgentOverview().Pending)
		a.addToast(ui.Toast{ID: "agent-pending", Title: title, Description: desc, Timeout: 10 * time.Second, Action: "去批准", OnAction: func() {
			a.layout.rightOpen = true
			a.activityOpen.agent = true
		}})
	}
	if a.agent.noticed {
		return
	}
	a.agent.noticed = true
	a.raise(false) // front, never the keyboard
	desc := "命令会输入到对应的终端标签页里执行，本次运行不再提示。可在设置中改为后台执行、关闭 MCP 服务或紧急停止"
	if a.Prefs.AgentExec == model.AgentExecBackground {
		desc = "命令在后台静默执行，本次运行不再提示。可在设置中关闭 MCP 服务或紧急停止"
	}
	a.addToast(ui.Toast{ID: "agent-takeover", Title: "Agent 开始接管 NextShell", Description: desc, Timeout: 10 * time.Second, Action: "管理", OnAction: func() { a.openSettings("Agent") }})
}

// pendingToast words the toast of requests waiting: the newest one's target and what it would do.
func pendingToast(ps []agent.Pending) (title, desc string) {
	title, desc = "Agent 请求等待批准", "请在右侧「Agent 活动」中处理"
	if len(ps) == 0 {
		return
	}
	p := ps[0]
	for _, q := range ps[1:] { // the gateway's list comes from a map: the newest is found, not taken last
		if q.CreatedAt.After(p.CreatedAt) {
			p = q
		}
	}
	if len(ps) > 1 {
		title = fmt.Sprintf("%d 个 Agent 请求等待批准", len(ps))
	}
	what := orDefault(agentTools[p.Tool], p.Tool) // as the activity feed words it: exec shows its command
	switch p.Tool {
	case "exec":
		what = orDefault(p.Summary, what)
	case "session_send_text":
		what += " " + p.Summary
	}
	desc = clip(strings.Join(strings.Fields(what), " "), 60) // one line: a toast is no place for a script
	if target := orDefault(p.TargetName, p.Target); target != "" {
		desc = target + " · " + desc
	}
	return
}

// agentActive reports recent agent activity, for the status bar.
func (a *App) agentActive() bool {
	return !a.agent.lastAt.IsZero() && a.now().Sub(a.agent.lastAt) < agentActiveFor
}

// handover is session_focus: the tab is selected and, at most once a minute, the window comes forward.
func (a *App) handover(id string) {
	i := a.tabIndex(id)
	if i < 0 {
		return
	}
	if a.agent.lastRaise.IsZero() || a.now().Sub(a.agent.lastRaise) >= raiseEvery {
		a.activateTab(i)
		a.raise(true)
		return
	}
	a.Active = i
}

// addAgentTab adds a tab an agent opened: appended in the background, the active tab and keyboard untouched.
func (a *App) addAgentTab(s *Session) {
	a.Tabs = append(a.Tabs, s)
	a.agent.badgedOpen++
	a.tabs.mru.Sync(a.tabIDs(), a.activeID())
}

// agentBadge is the small mark on a tab an agent opened.
func (a *App) agentBadge(c *ui.Context, s *Session) {
	if !s.ByAgent {
		return
	}
	t := c.Theme()
	ui.Row(c).Padding(0, 4).Radius(3).Background(t.Warning.Alpha(.18)).Tooltip("由 Agent 打开").Children(func() {
		ui.Text(c, "Agent").FontSize(10).Bold().TextColor(t.Warning)
	})
}
