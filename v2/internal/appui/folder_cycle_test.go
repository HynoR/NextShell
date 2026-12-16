package appui_test

import (
	"testing"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/model"
)

// cyclePlatform shows folders NextShell itself would not save: two in a cycle (an older server let a
// sync build one) and one whose parent is missing.
type cyclePlatform struct{ *fakePlatform }

func (p cyclePlatform) Snapshot() (appui.Snapshot, error) {
	s, e := p.fakePlatform.Snapshot()
	s.Folders = append(s.Folders,
		model.Folder{ID: "f1", Name: "环一", ParentID: "f2"},
		model.Folder{ID: "f2", Name: "环二", ParentID: "f1"},
		model.Folder{ID: "f3", Name: "孤儿", ParentID: "gone"},
		model.Folder{ID: "f4", Name: "正常"})
	return s, e
}

// Such folders still show in the tree, once each, so that their hosts stay in sight and the folders
// can be moved back.
func TestFoldersOutsideTheTreeStillShow(t *testing.T) {
	p := newPlatform(t)
	a := appui.New(cyclePlatform{p})
	tt := manager(a)
	tt.Frame()
	has(t, tt, "正常", "环一", "环二", "孤儿")
	n := 0
	for _, v := range tt.AccessAll() {
		if v.Role == ui.RoleTreeItem && v.Name == "环一" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("环一 shows %d times", n)
	}
}
