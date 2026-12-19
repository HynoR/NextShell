package desktop

import (
	"os"
	"os/exec"
	"runtime"
	"strings"

	"nextshell.dev/v2/internal/appui"
)

// knownEditors are the editors the settings offer by name. Full paths are stored, not command names:
// on Windows Notepad++ and Sublime Text are rarely on PATH, and VS Code's code.cmd flashes a console.
var knownEditors = []struct {
	name    string
	windows []string // %VAR%\rest
	exe     string   // the GUI program on a Windows PATH
	app     string   // the macOS bundle, in /Applications or ~/Applications
	command string   // on a Linux PATH
}{
	{"VS Code", []string{`LOCALAPPDATA\Programs\Microsoft VS Code\Code.exe`, `ProgramFiles\Microsoft VS Code\Code.exe`}, "Code.exe", "Visual Studio Code", "code"},
	{"Cursor", []string{`LOCALAPPDATA\Programs\cursor\Cursor.exe`}, "Cursor.exe", "Cursor", "cursor"},
	{"Sublime Text", []string{`ProgramFiles\Sublime Text\sublime_text.exe`, `ProgramFiles\Sublime Text 3\sublime_text.exe`}, "sublime_text.exe", "Sublime Text", "subl"},
	{"Notepad++", []string{`ProgramFiles\Notepad++\notepad++.exe`, `ProgramFiles(x86)\Notepad++\notepad++.exe`}, "notepad++.exe", "", ""},
}

// InstalledEditors lists the known editors found on this computer. It looks only at fixed places, then PATH.
func (p *Platform) InstalledEditors() []appui.Editor {
	exists := func(path string) bool { _, e := os.Stat(path); return e == nil }
	return installedEditors(runtime.GOOS, exists, exec.LookPath, os.Getenv)
}

// installedEditors finds the known editors on goos: each one's install places first, then PATH. A path it
// gives works with editorCommand: a .app goes through open -a, anything else is run with the file.
func installedEditors(goos string, exists func(string) bool, lookPath func(string) (string, error), getenv func(string) string) []appui.Editor {
	var found []appui.Editor
	for _, k := range knownEditors {
		var places []string
		command := k.command
		switch goos {
		case "windows":
			for _, w := range k.windows {
				env, rest, _ := strings.Cut(w, `\`)
				if dir := getenv(env); dir != "" {
					places = append(places, strings.TrimRight(dir, `\`)+`\`+rest)
				}
			}
			command = k.exe
		case "darwin":
			if k.app != "" {
				places = append(places, "/Applications/"+k.app+".app")
				if home := getenv("HOME"); home != "" {
					places = append(places, strings.TrimRight(home, "/")+"/Applications/"+k.app+".app")
				}
			}
			command = "" // the command-line tools are shell scripts beside the bundle
		}
		path := ""
		for _, p := range places {
			if exists(p) {
				path = p
				break
			}
		}
		if path == "" && command != "" {
			if p, e := lookPath(command); e == nil {
				path = p
			}
		}
		if path != "" {
			found = append(found, appui.Editor{Name: k.name, Path: path})
		}
	}
	return found
}
