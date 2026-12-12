package shellintegration

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"nextshell.dev/v2/internal/oscscan"
	"nextshell.dev/v2/internal/testutil"
)

// typed is what the tests type at the prompt after sourcing the file, and the commands the app should see.
const typed = "echo hi\nfalse\n echo secret\n(exit 3)\ncd sub\nexit\n"

var wantCommands = []oscscan.Command{
	{Line: "echo hi", Exit: 0, HasExit: true},
	{Line: "false", Exit: 1, HasExit: true},
	{Line: "", Exit: 0, HasExit: true}, // a leading space keeps the line out of the history: no line here either
	{Line: "(exit 3)", Exit: 3, HasExit: true},
	{Line: "cd sub", Exit: 0, HasExit: true},
}

// runInteractive types the source line and then typed into an interactive shell, and follows its output as
// the app does.
func runInteractive(t *testing.T, args ...string) oscscan.State {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, "osc7.sh")
	if e := os.WriteFile(file, []byte(File()), 0o600); e != nil {
		t.Fatal(e)
	}
	if e := os.Mkdir(filepath.Join(dir, "sub"), 0o700); e != nil {
		t.Fatal(e)
	}
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir, "TERM=dumb", "HISTFILE=/dev/null", "HISTCONTROL=ignorespace", "PATH=" + os.Getenv("PATH")}
	cmd.Stdin = strings.NewReader(". " + file + "\n" + typed)
	out, _ := cmd.CombinedOutput() // the prompts go to stderr: one pipe keeps the order
	var tr oscscan.Tracker
	tr.Write(out)
	s := tr.State()
	if real, e := filepath.EvalSymlinks(filepath.Join(dir, "sub")); e != nil || s.Cwd != filepath.Join(dir, "sub") && s.Cwd != real {
		t.Errorf("cwd %q, want %s\n%q", s.Cwd, filepath.Join(dir, "sub"), out)
	}
	if !s.Integrated {
		t.Fatalf("no prompt marks\n%q", out)
	}
	return s
}

func checkCommands(t *testing.T, s oscscan.State) {
	t.Helper()
	if len(s.History) != len(wantCommands) {
		t.Fatalf("commands %+v", s.History)
	}
	for i, c := range s.History {
		w := wantCommands[i]
		if c.Line != w.Line || c.Exit != w.Exit || c.HasExit != w.HasExit {
			t.Errorf("command %d: %+v, want %+v", i, c, w)
		}
	}
	if s.Running == nil || s.Running.Line != "exit" {
		t.Errorf("running %+v, want exit", s.Running)
	}
}

// The marks the hooks send give the app each command, its line and its status, in bash and zsh.
func TestHooksMarkCommands(t *testing.T) {
	testutil.RequirePOSIXRemote(t)
	for _, bash := range bashes(t) {
		t.Run(bash.name(), func(t *testing.T) {
			s := runInteractive(t, bash.path, "--noprofile", "--norc", "-i")
			if bash.major < 4 || bash.major == 4 && bash.minor < 4 {
				// No PS0 before 4.4: prompts and statuses are marked, the start of a command is not.
				if len(s.History) != 0 || s.Running != nil {
					t.Fatalf("%+v", s)
				}
				return
			}
			checkCommands(t, s)
		})
	}
	zsh, e := exec.LookPath("zsh")
	if e != nil {
		t.Log("UNVERIFIED: zsh is not installed")
		return
	}
	t.Run("zsh", func(t *testing.T) { checkCommands(t, runInteractive(t, zsh, "-f", "-i")) })
}
