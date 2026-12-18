package kit

import (
	"sync/atomic"

	"github.com/egoist/mygo/ui"
)

// Dialog is ui.Modal with the app's look: a dimming scrim, and a panel one
// step lighter than the window with a border, so it stands out in dark mode too.
func Dialog(c *ui.Context, open *bool, fn func()) ui.Element {
	return dialogPanel(c, open, func(ui.Element) { fn() })
}

// FormDialog is dialog for a form: a column width wide (DialogNarrow or DialogWide), its parts DialogGap
// apart, title in bold above what fn builds.
func FormDialog(c *ui.Context, open *bool, width float32, title string, fn func()) {
	Dialog(c, open, func() {
		ui.Column(c).Width(width).Gap(DialogGap).Children(func() {
			DialogTitle(c, title)
			fn()
		})
	})
}

// DialogButtons ends a form dialog: err in red when there is one, then 取消, which closes it, and the
// primary button label, whose click it returns.
func DialogButtons(c *ui.Context, open *bool, err, label string, disabled bool) bool {
	if err != "" {
		ui.Text(c, err).TextColor(c.Theme().Danger)
	}
	clicked := false
	ui.Row(c).FillWidth().Gap(8).Justify(ui.End).Children(func() {
		if ui.Button(c, "取消").Clicked() {
			*open = false
		}
		clicked = ui.PrimaryButton(c, label).Disabled(disabled).Clicked()
	})
	return clicked
}

// AlertButton is a button of alert. The one with focus is clicked by Enter: it must be the one that does no harm.
type AlertButton struct {
	Label         string
	Primary, Risk bool // filled in the main color, or in the danger color
	Focus         bool
}

// BackOut is the button that closes an alert without doing anything, and has its focus.
func BackOut(label string) AlertButton { return AlertButton{Label: label, Focus: true} }

// Action is the button that does what the alert asks about.
func Action(label string, risk bool) AlertButton {
	return AlertButton{Label: label, Primary: !risk, Risk: risk}
}

// Alert is the app's one look for a question: title and message in a dialog, buttons at the end. It
// returns the index of the button clicked, which closes it (*open turns false), or -1; Escape and a click
// outside close it too, choosing nothing.
func Alert(c *ui.Context, open *bool, title, message string, buttons ...AlertButton) int {
	return AlertWith(c, open, title, message, "", nil, buttons...)
}

// AlertWith is alert with code under the message: a command or path to check, in the monospace box of the
// host key dialog. Under it comes what more builds, unless that is nil.
func AlertWith(c *ui.Context, open *bool, title, message, code string, more func(), buttons ...AlertButton) int {
	chosen := -1
	t := c.Theme()
	dialogPanel(c, open, func(panel ui.Element) {
		panel.Role(ui.RoleAlertDialog).Label(title)
		ui.Column(c).Width(DialogNarrow).Gap(12).Children(func() {
			DialogTitle(c, title).FillWidth()
			if message != "" {
				ui.Text(c, message).FillWidth()
			}
			if code != "" {
				ui.Column(c).FillWidth().Padding(10, 12).Radius(t.Radius).Background(t.Background).Border(1, t.Border).Children(func() {
					ui.Text(c, code).Font("monospace").FontSize(FontSmall).FillWidth().Selectable()
				})
			}
			if more != nil {
				more()
			}
			ui.Row(c).FillWidth().Gap(8).Wrap().Justify(ui.End).Children(func() {
				for i, b := range buttons {
					var e ui.Element
					switch {
					case b.Risk:
						e = DangerButton(c, b.Label)
					case b.Primary:
						e = ui.PrimaryButton(c, b.Label)
					default:
						e = ui.Button(c, b.Label)
					}
					if b.Focus {
						e.AutoFocus()
					}
					if e.Clicked() {
						chosen = i
					}
				}
			})
		})
	})
	if chosen >= 0 {
		*open = false
	}
	return chosen
}

// DialogsBuilt counts the dialogs built, for a window to know that one shows.
var DialogsBuilt atomic.Int64

func dialogPanel(c *ui.Context, open *bool, fn func(panel ui.Element)) ui.Element {
	t := c.Theme()
	if *open {
		DialogsBuilt.Add(1)
	}
	return ui.DialogBase(c, open, func(backdrop, panel ui.Element) {
		backdrop.Background(Scrim(t))
		Floating(c, panel, LiftDialog).Padding(20)
		fn(panel)
	})
}
