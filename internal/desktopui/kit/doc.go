// Package kit is the desktop shell's widget set: the theme and its
// light, dark and automatic appearances, the sidebar splitter, the
// responsive layouts, navigation items and count pills, line icons, the
// list and panel helpers, tabs, toasts, the footer a page or a sheet keeps
// its actions in (a [Footer] of Buttons, each given the style and key its
// place calls for), and the touch and feedback kit.
//
// # The touch and feedback kit
//
// Every press answers back: a control sinks when pressed, springs back when
// released, and says what it did in its own place. The pieces, each a
// drop-in for the Fyne widget it replaces where there is one:
//
//   - [Button] for widget.Button: NewButton(label, style, tapped) with a
//     [ButtonStyle] — ButtonPrimary, ButtonSecondary, ButtonDanger (outlined,
//     never filled red), ButtonGhost, ButtonQuiet, ButtonPlain (words that
//     are a button where they stand: a fold's head, a way back),
//     ButtonOption (a choice, drawn chosen with Selected, with a Detail
//     line if it has one). It sinks SinkDepth pixels with the Pressed
//     colour and springs back; Key draws the key that presses it in a chip
//     ("Esc", "↵"); SetArm and Arm make it start pale and fill from the
//     left, which is what an answer's default does before Enter may give it
//     (decision BT); Nudge shakes it at a key that came too soon. Small is
//     a row's action, at a size that sits in a row of text; IconName is one
//     of the kit's line icons drawn in the label's colour. It embeds
//     widget.Button, so OnTapped, SetText, Disable and test.Tap work as
//     before, and Base is the widget.Button inside for code that walks a
//     window looking for Fyne's. It is the only button: the destructive
//     look and the key chip are its ButtonDanger and Key, not a second
//     widget beside it.
//   - [Check] for widget.Check: NewCheck(label, changed). The box pops and
//     the tick strokes in; nothing tints or flashes behind the row.
//   - [Toggle]: a pill of a few short choices, one chosen.
//   - [StrictLock]: a Strict mark as a lock — shut, open, or half lifted
//     while a lift waits for a person (LockStrict, LockOpen, LockLifting).
//   - [CopyButton]: says "Copied" with a green tick where it was clicked,
//     for CopiedTime, instead of a toast.
//   - [NavRow]: a row that goes somewhere; it tints under the pointer and
//     its chevron leans towards where it goes. [NewListNavRow] is the same
//     over a list's row that lays out its own columns, leaning the
//     [NavChevron] it keeps in one of them.
//   - [NewTagHint]: a small amber tag beside a value saying whose word it
//     is ("headless says"), with the whole of it in a tip.
//   - [Toaster]: toasts rise ToastRise pixels and fade in, and go the same
//     way; a new one replaces the one up in place.
//
// The timings are constants in motion.go (PressTime, ReleaseTime and the
// rest), and [Reduced] says whether motion is turned down — Fyne's own
// setting, FYNE_DISABLE_ANIMATIONS — in which case the kit changes colours
// and moves nothing.
//
// It began as a copy of psync's desktop widgets. It imports Fyne but never
// its GL driver (fyne.io/fyne/v2/app), so it builds, lints and tests on Fyne's
// test driver without a display; only the tagged `ladulas gui` build
// supplies a real app.
//
// Nothing here is package-level state that two windows, or two sections
// of one window, would share: what a page needs to lay itself out again
// is a [Relayout] the window owns, and a toast belongs to a [Toaster]
// made for one window. The package-level tables (colours, icon paths)
// are read-only.
package kit
