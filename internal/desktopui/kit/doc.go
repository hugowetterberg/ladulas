// Package kit is the desktop shell's widget set: the theme and its
// light, dark and automatic appearances, the sidebar splitter, the
// responsive layouts, navigation items and count pills, line icons, the
// list and panel helpers, tabs and toasts.
//
// It was copied from psync's desktop app rather than imported, since
// psync's packages are internal to it. It imports Fyne but never its GL
// driver (fyne.io/fyne/v2/app), so it builds, lints and tests on Fyne's
// test driver without a display; only the tagged `ladulas gui` build
// supplies a real app.
//
// Nothing here is package-level state that two windows, or two sections
// of one window, would share: what a page needs to lay itself out again
// is a [Relayout] the window owns, and a toast belongs to a [Toaster]
// made for one window. The package-level tables (colours, icon paths)
// are read-only.
package kit
