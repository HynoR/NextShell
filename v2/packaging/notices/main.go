// Notices prints THIRD_PARTY_NOTICES.txt, which mygo.json ships with the app: the licenses of the Go
// modules linked into it on any released platform, then other.txt, those go list does not know (Go itself,
// the terminal's native library; check it when mygo is upgraded). After a change of go.mod, from v2/:
//
//	go run ./packaging/notices > packaging/THIRD_PARTY_NOTICES.txt
package main

import (
	"bytes"
	_ "embed"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

//go:embed other.txt
var other string

// platforms are those of v2-release.yml.
var platforms = []string{"darwin/amd64", "darwin/arm64", "linux/amd64", "windows/amd64", "windows/arm64"}

var licenseFile = regexp.MustCompile(`(?i)^(licen[sc]e|copying|notice|patents)([-.].*)?$`)

func main() {
	out, e := notices()
	if e != nil {
		log.Fatal(e)
	}
	os.Stdout.WriteString(out)
}

func notices() (string, error) {
	files := map[string][]string{} // by "module version"
	for _, p := range platforms {
		goos, goarch, _ := strings.Cut(p, "/")
		cmd := exec.Command("go", "list", "-deps", "-tags", "mygo_nodownload,mygo_noinspector", // as mygo build does
			"-f", "{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}}\t{{.Dir}}\t{{$.Dir}}{{end}}{{end}}", "nextshell.dev/v2/cmd/nextshell")
		cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch, "CGO_ENABLED=0")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, e := cmd.Output()
		if e != nil {
			return "", fmt.Errorf("go list for %s: %w\n%s", p, e, &stderr)
		}
		for line := range strings.Lines(string(out)) {
			f := strings.Split(strings.TrimSpace(line), "\t")
			if len(f) != 3 {
				continue // the standard library and our own packages
			}
			// The module's license, and that of code it took from elsewhere, beside the package.
			for dir := f[2]; ; dir = filepath.Dir(dir) {
				entries, e := os.ReadDir(dir)
				if e != nil {
					return "", e
				}
				for _, x := range entries {
					name := filepath.Join(dir, x.Name())
					if !x.IsDir() && filepath.Ext(name) != ".go" && licenseFile.MatchString(x.Name()) && !slices.Contains(files[f[0]], name) {
						files[f[0]] = append(files[f[0]], name)
					}
				}
				if dir == f[1] {
					break
				}
			}
			if len(files[f[0]]) == 0 {
				return "", fmt.Errorf("%s has no license file", f[0])
			}
		}
	}
	var b strings.Builder
	b.WriteString("NextShell is licensed under the GNU General Public License, version 3 (see LICENSE).\nIt includes the third-party software below, under these licenses.\n")
	rule := strings.Repeat("=", 80)
	modules := make([]string, 0, len(files))
	for m := range files {
		modules = append(modules, m)
	}
	slices.Sort(modules)
	for _, m := range modules {
		fmt.Fprintf(&b, "\n%s\n%s\n%s\n", rule, m, rule)
		slices.Sort(files[m])
		for _, name := range files[m] {
			text, e := os.ReadFile(name)
			if e != nil {
				return "", e
			}
			fmt.Fprintf(&b, "\n%s\n", strings.Trim(strings.ReplaceAll(string(text), "\r\n", "\n"), "\n"))
		}
	}
	return b.String() + "\n" + other, nil
}
