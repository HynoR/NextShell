package main

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
)

// Every package ships the licenses, and those of the dependencies as go.mod has them now.
func TestNoticesAreCurrentAndShipped(t *testing.T) {
	want, e := notices()
	if e != nil {
		t.Fatal(e)
	}
	got, e := os.ReadFile("../THIRD_PARTY_NOTICES.txt")
	if e != nil {
		t.Fatal(e)
	}
	if string(got) != want {
		t.Error("stale: run go run ./packaging/notices > packaging/THIRD_PARTY_NOTICES.txt in v2/")
	}
	raw, e := os.ReadFile("../../mygo.json")
	if e != nil {
		t.Fatal(e)
	}
	var config struct{ Resources []string }
	if e = json.Unmarshal(raw, &config); e != nil {
		t.Fatal(e)
	}
	for _, f := range []string{"../LICENSE", "packaging/THIRD_PARTY_NOTICES.txt"} {
		if !slices.Contains(config.Resources, f) {
			t.Errorf("mygo.json does not ship %s", f)
		}
	}
}
