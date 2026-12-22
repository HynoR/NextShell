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

// FittedDialog is FormDialog for contents that can be higher than the window: the panel stays inside it, and
// the parts of fn with Shrink(1) and MinHeight(0), scrolls, give way to the others.
func FittedDialog(c *ui.Context, open *bool, width float32, title string, fn func()) {
	dialogPanel(c, open, func(panel ui.Element) {
		panel.Shrink(1).MinHeight(0)
		ui.Column(c).Width(width).Shrink(1).MinHeight(0).Gap(DialogGap).Children(func() {
			DialogTitle(c, title)
			fn()
		})
	})
}

// DialogButtons ends a form dialog: err in red when there is one (a save that failed; a field's own
// problem shows under the field), then 取消, which closes it, and the primary button label, whose click it
// returns.
func DialogButtons(c *ui.Context, open *bool, err, label string, disabled bool) bool {
	return DialogButtonsWith(c, open, err, label, disabled, ButtonsOptions{})
}

// ButtonsOptions are what some form dialogs add to DialogButtons.
type ButtonsOptions struct {
	Lead        func() // a button at the far left, apart from the others (全部取消 of a batch of connections)
	Extra       func() // a secondary button between 取消 and the primary one (预览)
	FocusCancel bool   // 取消 has the focus: the primary action weakens security or loses data (the Enter rule)
	Ignore      bool   // the clicks of this frame do not count (a key still held from before the dialog)
	Danger      bool   // the primary action cannot be undone: it is filled in the danger color
}

// DialogButtonsWith is DialogButtons with options.
func DialogButtonsWith(c *ui.Context, open *bool, err, label string, disabled bool, o ButtonsOptions) bool {
	if err != "" {
		ui.Text(c, err).TextColor(c.Theme().Danger).FillWidth()
	}
	clicked := false
	ui.Row(c).FillWidth().Gap(8).Justify(ui.End).AlignItems(ui.Center).Children(func() {
		if o.Lead != nil {
			o.Lead()
			ui.Spacer(c).Grow(1)
		}
		cancel := ui.Button(c, "取消")
		if o.FocusCancel {
			cancel.AutoFocus()
		}
		if cancel.Clicked() && !o.Ignore {
			*open = false
		}
		if o.Extra != nil {
			o.Extra()
		}
		var primary ui.Element
		if o.Danger {
			primary = PrimaryDanger(c, label, disabled)
		} else {
			primary = PrimaryButton(c, label, disabled)
		}
		clicked = primary.Clicked() && !o.Ignore
	})
	return clicked
}

// AlertButton is a button of alert. The one with focus is clicked by Enter, so the Enter rule of
// docs/v2/UI-SPEC.md decides it: Enter never lands on an action that loses data or weakens security
// (deleting, discarding edits, trusting a host key); saving counts as safe. The one exception is the
// dialog of a host key that changed, whose safe answer, 断开, is the primary button.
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
	dialogPanel(c, open, func(panel ui.Element) {
		panel.Role(ui.RoleAlertDialog).Label(title)
		panel.Shrink(1).MinHeight(0)
		ui.Column(c).Width(DialogNarrow).Shrink(1).MinHeight(0).Gap(12).Children(func() {
			DialogTitle(c, title).FillWidth()
			// A script or a program's output can be higher than the window: it scrolls, the buttons stay.
			if message != "" || code != "" {
				ui.Scroll(c).FillWidth().Shrink(1).MinHeight(0).Children(func() {
					ui.Column(c).FillWidth().Gap(12).Children(func() {
						if message != "" {
							ui.Text(c, message).FillWidth()
						}
						if code != "" {
							CodeBox(c).Children(func() {
								ui.Text(c, code).Font("monospace").FontSize(FontSmall).FillWidth().Selectable()
							})
						}
					})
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
		backdrop.Background(Scrim(t)).Padding(2 * Space) // a panel as high as the window keeps its edges
		Floating(c, panel, LiftDialog).Padding(20)
		fn(panel)
	})
}

// CodeBox is the box that sets apart text to read or check letter by letter: a command, a path, a host
// key's fingerprint, a program's raw output, a terminal's last lines.
func CodeBox(c *ui.Context) ui.Element {
	t := c.Theme()
	return codeBoxFace(c).Background(t.Background).Border(1, t.Border)
}

// CodeBoxTone is CodeBox on its tone's tint, for text that says something is wrong (a host key that
// changed): the tone's color faint behind it and on its hairline.
func CodeBoxTone(c *ui.Context, tone Tone) ui.Element {
	col, _, _ := toneFace(c.Theme(), tone)
	return codeBoxFace(c).Background(col.Alpha(.08)).Border(1, col.Alpha(.4))
}

func codeBoxFace(c *ui.Context) ui.Element {
	return ui.Column(c).FillWidth().Padding(10, 12).Gap(6).Radius(c.Theme().Radius)
}

// PrimaryDanger is DangerButton as the primary button of a form dialog: disabled, a plain one.
func PrimaryDanger(c *ui.Context, label string, disabled bool) ui.Element {
	if disabled {
		return ui.Button(c, label).Disabled(true)
	}
	return DangerButton(c, label)
}
