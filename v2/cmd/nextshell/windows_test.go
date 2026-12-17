package main

import (
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

func TestCloseOnCmdW(t *testing.T) {
	afterFrame = func(f func()) { f() }
	closed, frames := 0, 0
	tt := ui.NewTester(closeOnCmdW(func(c *ui.Context) { frames++; ui.Text(c, "settings") }, func() { closed++ }), 300, 200)
	tt.Key(ui.Cmd, ui.KeyS)
	tt.Key(ui.Ctrl|ui.Shift, ui.KeyW)
	if closed != 0 {
		t.Fatal("only Cmd+W closes the window")
	}
	tt.Key(ui.Cmd, ui.KeyW)
	if closed != 1 || frames == 0 {
		t.Fatalf("closed=%d frames=%d: Cmd+W closes once and the view still draws", closed, frames)
	}
}

// Each new editor window is off the corner of every other one and inside the work area, whatever its size.
func TestCascadeStaysVisibleAndApart(t *testing.T) {
	work := mygo.Rectangle{X: 0, Y: 25, Width: 1440, Height: 835}
	for _, first := range []mygo.Rectangle{
		{X: 240, Y: 92, Width: 960, Height: 700},
		{X: 0, Y: 25, Width: 720, Height: 835},     // the left half
		{X: 0, Y: 25, Width: 1440, Height: 835},    // all of it
		{X: 1300, Y: 700, Width: 960, Height: 700}, // hanging over the corner
	} {
		open := []mygo.Rectangle{first}
		n := 12
		if first.Width == work.Width {
			n = 3 // as many corners as a window of nearly the whole screen has
		}
		for range n {
			r := cascade(open[len(open)-1], work, open)
			if r.X < work.X || r.Y < work.Y || r.X+r.Width > work.X+work.Width || r.Y+r.Height > work.Y+work.Height {
				t.Fatal("off the screen", first, r)
			}
			for _, o := range open {
				if o.X == r.X && o.Y == r.Y {
					t.Fatal("on top of another", first, open, r)
				}
			}
			open = append(open, r)
		}
	}
	if r := cascade(mygo.Rectangle{X: 240, Y: 92, Width: 960, Height: 700}, work, nil); r != (mygo.Rectangle{X: 272, Y: 124, Width: 960, Height: 700}) {
		t.Fatal("one step down and right", r)
	}
}
