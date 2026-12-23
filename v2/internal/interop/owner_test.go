//go:build interop

package interop

import (
	"context"
	"strings"
	"testing"

	"nextshell.dev/v2/internal/remoteedit"
	"nextshell.dev/v2/internal/sftpfs"
)

// Saving a file replaces it, so the new one has to be given back the old one's owner, group and mode. Root
// can do all of it; another user keeps the group if it is one of theirs, and never a setuid bit that would
// now stand for them.
func TestRemoteEditKeepsOwner(t *testing.T) {
	c := Start(t, Spec{Variant: Debian, Ports: []int{22, 2222}})
	c.Exec(t, `install -d -m 700 /root/.ssh && cp /home/tester/.ssh/authorized_keys /root/.ssh/ && chown root:root /root/.ssh/authorized_keys && /usr/sbin/sshd -p 2222 -o PermitRootLogin=yes -o PidFile=none`)
	c.Exec(t, `cd /home/tester && for f in web:33:33:640 suid:33:33:4750 sudo:0:27:4660 other:0:33:644; do IFS=:; set -- $f; echo old > $1; chown $2:$3 $1; chmod $4 $1; done`)
	save := func(sc *sftpfs.Client, name string) string {
		t.Helper()
		p := "/home/tester/" + name
		doc, err := remoteedit.Open(sc, p)
		if err != nil {
			t.Fatal(name, err)
		}
		if _, err = remoteedit.Save(context.Background(), sc, doc, "new\n"); err != nil {
			t.Fatal(name, err)
		}
		return strings.TrimSpace(c.Exec(t, "cat "+p+"; stat -c '%u:%g %a' "+p))
	}

	o := c.KeyOptions(Keys.Ed25519)
	o.Connection.User, o.Connection.Port = "root", c.Ports[2222]
	raw, cleanup, err := Dial(t, o).OpenSFTPContext(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	root := &sftpfs.Client{Client: raw}
	for name, want := range map[string]string{"web": "new\n33:33 640", "suid": "new\n33:33 4750"} {
		if got := save(root, name); got != want {
			t.Errorf("root, %s: %q, want %q", name, got, want)
		}
	}

	tester, _ := sftpOn(t, c)
	u, g, _ := strings.Cut(c.Exec(t, "id -u tester; id -g tester"), "\n")
	for name, want := range map[string]string{"sudo": "new\n" + u + ":27 660", "other": "new\n" + u + ":" + g + " 644"} {
		if got := save(tester, name); got != want {
			t.Errorf("tester, %s: %q, want %q", name, got, want)
		}
	}
}
