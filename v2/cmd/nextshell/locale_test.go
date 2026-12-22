package main

import (
	"slices"
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/i18n"
	"github.com/egoist/mygo/ui"
)

// MyGo's own texts follow the app's language, never the system's: with Chinese the only language declared, a
// reader of English (or of any other language) gets the Chinese the rest of the app is written in, and the
// translation is linked, so a text field's menu says 粘贴, not Paste.
//
// App.Locale itself needs the running app (it asks the system on the main thread), so the resolution is
// checked by the rule MyGo documents for it (SetLanguages, Locale): the user's best match among the app's
// languages, else the first of them.
func TestMyGoTextsAreChineseOnAnEnglishSystem(t *testing.T) {
	declareLanguages()
	langs := mygo.App.Languages()
	if !slices.Equal(langs, []string{"zh-Hans"}) {
		t.Fatal("the app's languages:", langs)
	}
	for _, preferred := range [][]string{{"en-US"}, {"en-GB", "de-DE"}, {"ja-JP"}, {"zh-Hans-CN"}, {"zh-TW"}} {
		shown := i18n.Match(preferred, langs)
		if shown == "" {
			shown = langs[0]
		}
		if shown != "zh-Hans" {
			t.Fatalf("a reader of %v is shown %q", preferred, shown)
		}
	}
	var text string
	tt := ui.NewTester(func(c *ui.Context) { ui.TextInput(c, &text).Label("field") }, 300, 80)
	tt.SetLocale(langs[0])
	if e := tt.RightClick("field"); e != nil {
		t.Fatal(e)
	}
	if menu := tt.Menu(); !slices.Contains(menu, "粘贴") || slices.Contains(menu, "Paste") {
		t.Fatal("a text field's menu:", menu)
	}
}
