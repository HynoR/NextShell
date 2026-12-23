// Package tabswitch implements a UI-independent Ctrl+Tab transaction.
package tabswitch

import "slices"

type MRU struct {
	Order  []string
	Cycle  []string
	Index  int
	Origin string
}

func (m *MRU) Active() bool { return len(m.Cycle) > 0 }
func (m *MRU) Preview() string {
	if !m.Active() {
		return ""
	}
	return m.Cycle[m.Index]
}
func (m *MRU) Touch(id string) {
	if id == "" {
		return
	}
	m.Order = append([]string{id}, slices.DeleteFunc(m.Order, func(x string) bool { return x == id })...)
}

// Sync prunes closed tabs. The cycle is deliberately frozen until Ctrl release.
// Activation outside the preview (mouse/new tab) cancels a pending transaction.
func (m *MRU) Sync(live []string, current string) {
	m.Order = slices.DeleteFunc(m.Order, func(x string) bool { return !slices.Contains(live, x) })
	if m.Active() && current != m.Origin {
		m.Cycle = nil
	}
	if !m.Active() {
		m.Touch(current)
	}
	for _, x := range live {
		if !slices.Contains(m.Order, x) {
			m.Order = append(m.Order, x)
		}
	}
}

// Rename gives tab id's place, also in a cycle under way, to next, which replaced it.
func (m *MRU) Rename(id, next string) {
	for _, ids := range [][]string{m.Order, m.Cycle} {
		if i := slices.Index(ids, id); i >= 0 {
			ids[i] = next
		}
	}
	if m.Origin == id {
		m.Origin = next
	}
}
func (m *MRU) Step(live []string, current string, reverse bool) string {
	m.Sync(live, current)
	if !m.Active() {
		if len(live) < 2 {
			return current
		}
		m.Origin = current
		m.Cycle = append([]string(nil), m.Order...)
		m.Index = 0
	}
	delta := 1
	if reverse {
		delta = -1
	}
	for range len(m.Cycle) {
		m.Index = (m.Index + delta + len(m.Cycle)) % len(m.Cycle)
		if slices.Contains(live, m.Preview()) {
			return m.Preview()
		}
	}
	m.Cycle = nil
	return current
}
func (m *MRU) Commit() string { id := m.Preview(); m.Cycle = nil; m.Touch(id); return id }
func (m *MRU) Cancel(live []string) string {
	id := m.Origin
	m.Cycle = nil
	if slices.Contains(live, id) {
		return id
	}
	return ""
}
