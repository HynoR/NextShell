// SPDX-License-Identifier: MIT
// Copyright (c) 2026 NextShell contributors
// Original minimal SVG geometry; no external icon package or font is required.
package kit

import "github.com/egoist/mygo/ui"

// IconSVG is an icon drawn from SVG body in the app's one stroke style.
func IconSVG(body string) *ui.SVG {
	return ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round">` + body + `</svg>`))
}

// Icons are the app's icons by name.
var Icons = map[string]*ui.SVG{
	"settings":      IconSVG(`<circle cx="12" cy="12" r="3"/><path d="M12 2v3m0 14v3M2 12h3m14 0h3M4.9 4.9 7 7m10 10 2.1 2.1M4.9 19.1 7 17m10-10 2.1-2.1"/><circle cx="12" cy="12" r="7"/>`),
	"diagnostics":   IconSVG(`<circle cx="12" cy="12" r="8"/><path d="M12 1v5m0 12v5M1 12h5m12 0h5m-9-11-4 11h5l-4 9"/>`),
	"terminal":      IconSVG(`<rect x="3" y="4" width="18" height="16" rx="3"/><path d="m7 9 3 3-3 3m6 0h4"/>`),
	"server":        IconSVG(`<rect x="4" y="3" width="16" height="7" rx="2"/><rect x="4" y="14" width="16" height="7" rx="2"/><path d="M8 6.5h.1M8 17.5h.1"/>`),
	"folder":        IconSVG(`<path d="M3 8V6a2 2 0 0 1 2-2h5l3 3h6a2 2 0 0 1 2 2v10H3z"/>`),
	"file":          IconSVG(`<path d="M6 3h8l5 5v13H6zM14 3v6h5"/>`),
	"keys":          IconSVG(`<circle cx="8" cy="9" r="5"/><path d="m12 13 8 8m-4-4 3-3m-6 0 3-3"/>`),
	"trusted":       IconSVG(`<path d="M12 3 5 6v5c0 4.700 2.800 8.200 7 10 4.200-1.800 7-5.300 7-10V6z"/><path d="m9 11.500 2.200 2.200 3.900-4"/>`), // the servers' keys, beside the user's own (keys)
	"proxies":       IconSVG(`<circle cx="5" cy="12" r="3"/><circle cx="19" cy="5" r="3"/><circle cx="19" cy="19" r="3"/><path d="m8 10 8-4m-8 8 8 4"/>`),
	"data":          IconSVG(`<path d="M12 3v12m-4-4 4 4 4-4M4 16v5h16v-5"/>`),
	"cloud":         IconSVG(`<path d="M7 18a5 5 0 0 1-1-10 6 6 0 0 1 11-2 6 6 0 0 1 1 12z"/>`),
	"agent":         IconSVG(`<rect x="4" y="6" width="16" height="14" rx="4"/><path d="M12 2v4m-5 6h1m8 0h1m-9 4h6M1 11v4m22-4v4"/>`),
	"trash":         IconSVG(`<path d="M4 7h16M9 7V4h6v3m-9 0 1 14h10l1-14M10 11v6m4-6v6"/>`),
	"alert":         IconSVG(`<path d="M12 3.5 2.5 20h19z"/><path d="M12 10v4.5m0 2.5h.01"/>`),
	"info":          IconSVG(`<circle cx="12" cy="12" r="9"/><path d="M12 11v6m0-9.5h.01"/>`),
	"search":        IconSVG(`<circle cx="11" cy="11" r="7"/><path d="m20 20-4-4"/>`),
	"plus":          IconSVG(`<path d="M12 5v14M5 12h14"/>`),
	"close":         IconSVG(`<path d="M6 6l12 12M18 6 6 18"/>`),
	"up":            IconSVG(`<path d="M12 19V5m-6 6 6-6 6 6"/>`),
	"refresh":       IconSVG(`<path d="M20 11a8 8 0 1 0-2 6m2-12v6h-6"/>`),
	"upload":        IconSVG(`<path d="M12 16V4m-5 5 5-5 5 5M4 17v2a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2v-2"/>`),
	"download":      IconSVG(`<path d="M12 4v12m-5-5 5 5 5-5M4 17v2a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2v-2"/>`),
	"edit":          IconSVG(`<path d="M4 20h4L19 9l-4-4L4 16v4Zm9-13 4 4"/>`),
	"panel-left":    IconSVG(`<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M9 4v16"/>`),
	"panel-right":   IconSVG(`<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M15 4v16"/>`),
	"chevron-down":  IconSVG(`<path d="m6 9 6 6 6-6"/>`),
	"chevron-right": IconSVG(`<path d="m9 6 6 6-6 6"/>`),
	"chevron-up":    IconSVG(`<path d="m6 15 6-6 6 6"/>`),
	"transfer":      IconSVG(`<path d="M7 20V4M3 8l4-4 4 4m6-4v16m4-4-4 4-4-4"/>`),
	"cpu":           IconSVG(`<rect x="6" y="6" width="12" height="12" rx="2"/><path d="M9 2v4m6-4v4M9 18v4m6-4v4M2 9h4m-4 6h4m12-6h4m-4 6h4"/>`),
	"globe":         IconSVG(`<circle cx="12" cy="12" r="9"/><path d="M3 12h18M12 3a14 14 0 0 1 0 18M12 3a14 14 0 0 0 0 18"/>`),
	"play":          IconSVG(`<path d="M7 4.5v15l12-7.5z"/>`),
	"link":          IconSVG(`<path d="M10 14a4 4 0 0 0 5.7 0l3-3a4 4 0 0 0-5.7-5.7l-1 1m1 5.7a4 4 0 0 0-5.7 0l-3 3a4 4 0 0 0 5.7 5.7l1-1"/>`),
	"eye":           IconSVG(`<path d="M2 12s3.6-7 10-7 10 7 10 7-3.6 7-10 7S2 12 2 12z"/><circle cx="12" cy="12" r="3"/>`),
	"more":          IconSVG(`<path d="M5 12h.01M12 12h.01M19 12h.01" stroke-width="3"/>`),
	"history":       IconSVG(`<path d="M3 12a9 9 0 1 0 3-6.7L3 8"/><path d="M3 3v5h5"/><path d="M12 7v5l3 2"/>`),
	"arrow-left":    IconSVG(`<path d="M19 12H5m7 7-7-7 7-7"/>`),
	"arrow-right":   IconSVG(`<path d="M5 12h14m-7-7 7 7-7 7"/>`),
	"users":         IconSVG(`<circle cx="9" cy="8" r="4"/><path d="M2 21a7 7 0 0 1 14 0"/><path d="M16 4a4 4 0 0 1 0 8m6 9a7 7 0 0 0-4-6.3"/>`), // a shared space
	"star":          IconSVG(`<path d="m12 3 2.7 5.8 6.3.8-4.6 4.4 1.2 6.3L12 17.2 6.4 20.300l1.200-6.300L3 9.600l6.300-.8z"/>`),
	"computer":      IconSVG(`<rect x="4" y="5" width="16" height="11" rx="2"/><path d="M2 20h20"/>`),
	"lock":          IconSVG(`<rect x="4" y="11" width="16" height="10" rx="2"/><path d="M8 11V7a4 4 0 0 1 8 0v4"/>`), // a personal space
	"broadcast":     IconSVG(`<path d="M3 5.5v13l8.5-6.5zM12.5 5.5v13l8.5-6.5z"/>`),                                   // a snippet sent to every session
}

// Chevron is the disclosure arrow of a section: pointing down when it is open, right when it is shut.
func Chevron(open bool) *ui.SVG {
	if open {
		return Icons["chevron-down"]
	}
	return Icons["chevron-right"]
}
