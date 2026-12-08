// The Wails shell (gui.go) and its stub (stub.go) both step aside in a
// `-tags fyne` build, which builds the Fyne shell instead
// (cmd/ladulas/gui_fyne.go). This file keeps the package from being empty
// there, so that `go vet -tags fyne ./...` and the linter have a package to
// look at rather than an error about one. It goes when Wails does.

package gui
