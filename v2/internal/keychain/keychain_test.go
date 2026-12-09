package keychain

import (
	"bytes"
	"os"
	"testing"
)

// The real keychain is touched only when asked: NEXTSHELL_KEYCHAIN_TEST=1.
func TestRoundTrip(t *testing.T) {
	if os.Getenv("NEXTSHELL_KEYCHAIN_TEST") == "" || !Available() {
		t.Skip("set NEXTSHELL_KEYCHAIN_TEST=1 on macOS to use the login keychain")
	}
	k := Keychain{Service: "dev.nextshell.v2.selftest"}
	acct := "roundtrip"
	defer k.Delete(acct)
	if _, found, e := k.Load(acct); e != nil || found {
		t.Fatal("before", found, e)
	}
	want := bytes.Repeat([]byte{0xab}, 32)
	if e := k.Save(acct, want); e != nil {
		t.Fatal(e)
	}
	got, found, e := k.Load(acct)
	if e != nil || !found || !bytes.Equal(got, want) {
		t.Fatal(got, found, e)
	}
	want[0] = 1
	if e := k.Save(acct, want); e != nil { // replaces
		t.Fatal(e)
	}
	if got, _, _ = k.Load(acct); !bytes.Equal(got, want) {
		t.Fatal("not replaced")
	}
	if e := k.Delete(acct); e != nil {
		t.Fatal(e)
	}
	if _, found, _ = k.Load(acct); found {
		t.Fatal("not deleted")
	}
}

func TestNamesNeedNoQuoting(t *testing.T) {
	if !Available() {
		t.Skip()
	}
	if e := (Keychain{Service: "x"}).Save("a b; delete-keychain", []byte{1}); e == nil {
		t.Fatal("an account name that would break the command line was accepted")
	}
}
