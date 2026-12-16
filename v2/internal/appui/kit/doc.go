// Package kit is the component library of NextShell 2's interface (docs/v2/UI-SPEC.md, section 4): the
// tokens and the theme, the icons, and every shared component that needs nothing but a *ui.Context.
// Feature code in package appui takes its styles from here as kit.X and writes no style numbers of its
// own; what also needs the app's state stays in appui's kit_*.go files.
package kit
