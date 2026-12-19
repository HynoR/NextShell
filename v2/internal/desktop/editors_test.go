package desktop

import (
	"errors"
	"reflect"
	"testing"

	"nextshell.dev/v2/internal/appui"
)

// Each OS's places are looked at in order, then PATH; a missing variable or file is no editor.
func TestInstalledEditors(t *testing.T) {
	ed := func(name, path string) appui.Editor { return appui.Editor{Name: name, Path: path} }
	cases := []struct {
		name  string
		goos  string
		env   map[string]string
		files []string
		path  map[string]string
		want  []appui.Editor
	}{
		{"windows install places, the GUI program, x86 Notepad++", "windows",
			map[string]string{"LOCALAPPDATA": `C:\Users\u\AppData\Local`, "ProgramFiles": `C:\Program Files`, "ProgramFiles(x86)": `C:\Program Files (x86)\`},
			[]string{`C:\Users\u\AppData\Local\Programs\Microsoft VS Code\Code.exe`, `C:\Program Files\Sublime Text 3\sublime_text.exe`, `C:\Program Files (x86)\Notepad++\notepad++.exe`},
			map[string]string{"code": `C:\Users\u\AppData\Local\Programs\Microsoft VS Code\bin\code.cmd`},
			[]appui.Editor{ed("VS Code", `C:\Users\u\AppData\Local\Programs\Microsoft VS Code\Code.exe`), ed("Sublime Text", `C:\Program Files\Sublime Text 3\sublime_text.exe`), ed("Notepad++", `C:\Program Files (x86)\Notepad++\notepad++.exe`)}},
		{"windows machine-wide VS Code, Cursor only on PATH", "windows",
			map[string]string{"ProgramFiles": `C:\Program Files`},
			[]string{`C:\Program Files\Microsoft VS Code\Code.exe`, `C:\Program Files\Notepad++\notepad++.exe`},
			map[string]string{"Cursor.exe": `D:\Tools\Cursor\Cursor.exe`, "cursor": `D:\Tools\Cursor\cursor.cmd`},
			[]appui.Editor{ed("VS Code", `C:\Program Files\Microsoft VS Code\Code.exe`), ed("Cursor", `D:\Tools\Cursor\Cursor.exe`), ed("Notepad++", `C:\Program Files\Notepad++\notepad++.exe`)}},
		{"macOS bundles, the user's Applications too, no PATH", "darwin",
			map[string]string{"HOME": "/Users/u"},
			[]string{"/Applications/Visual Studio Code.app", "/Users/u/Applications/Sublime Text.app"},
			map[string]string{"cursor": "/usr/local/bin/cursor"},
			[]appui.Editor{ed("VS Code", "/Applications/Visual Studio Code.app"), ed("Sublime Text", "/Users/u/Applications/Sublime Text.app")}},
		{"linux PATH", "linux", nil, nil,
			map[string]string{"code": "/usr/bin/code", "subl": "/usr/local/bin/subl", "notepad++.exe": "/x"},
			[]appui.Editor{ed("VS Code", "/usr/bin/code"), ed("Sublime Text", "/usr/local/bin/subl")}},
		{"nothing installed", "windows", map[string]string{"ProgramFiles": `C:\Program Files`}, nil, nil, nil},
	}
	for _, c := range cases {
		files := map[string]bool{}
		for _, f := range c.files {
			files[f] = true
		}
		look := func(name string) (string, error) {
			if p, ok := c.path[name]; ok {
				return p, nil
			}
			return "", errors.New("not found")
		}
		got := installedEditors(c.goos, func(p string) bool { return files[p] }, look, func(k string) string { return c.env[k] })
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s:\n got %v\nwant %v", c.name, got, c.want)
		}
	}
}
