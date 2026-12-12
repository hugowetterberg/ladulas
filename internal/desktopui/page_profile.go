package desktopui

import (
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
	"github.com/hugowetterberg/ladulas/internal/frontend"
)

// A profile of profiles.yaml (decision BQ), as a page slid in over the
// Secrets page: its variables, a lock on each as on a server's environment,
// and its api:// endpoints. It is a page rather than a sheet for the
// reason a server's editor is, and for one of its own: the lock opens the
// secret picker, which is a sheet, and a sheet over a sheet closes the
// first. Only the variables and the endpoints are edited here; anything
// else the profile sets is drawn, and kept as written.

// The words on a profile's page.
const (
	addProfileLabel    = "Add profile"
	removeProfileLabel = "Remove profile"
	profileVarsNote    = "Set for an env file that names this profile. A value " +
		"is written as it stands, so a secret goes in as its reference."
	profileEndpointsNote = "What api://name resolves to under this profile, " +
		"in place of the template."
)

// profilePage reads the profiles and draws the one called id, or a new one.
// Call it on the UI goroutine.
func (u *UI) profilePage(id string) fyne.CanvasObject {
	back := u.backTo(desktop.SecretsTitle, desktop.Route{Name: desktop.RouteSecrets})
	holder := container.NewStack(page(back, kit.Heading(desktop.ProfileTitle(id)), kit.Muted("Reading…")))
	tools := u.host.Tools()
	on := u.page

	u.Go(func() {
		cfg, err := tools.SecretsConfig()

		u.do(func() {
			if u.page != on {
				return
			}

			var obj fyne.CanvasObject
			if err != nil {
				obj = page(back, kit.Heading(desktop.ProfileTitle(id)), kit.Wrapped(sentence(err.Error())))
			} else {
				obj = u.profileEditor(cfg, id, back)
			}

			holder.Objects = []fyne.CanvasObject{obj}
			holder.Refresh()
		})
	})

	return holder
}

func (u *UI) profileEditor(cfg frontend.SecretsConfig, id string, back fyne.CanvasObject) fyne.CanvasObject {
	list := desktop.Route{Name: desktop.RouteSecrets}

	var (
		profile frontend.SecretsProfile
		found   bool
	)

	for _, p := range cfg.Profiles {
		if p.Name == id {
			profile, found = p, true
		}
	}

	if !found && id != desktop.NewEntry {
		return page(back, kit.Heading(desktop.ProfileTitle(id)), kit.Wrapped("There is no profile called "+id+"."))
	}

	name := widget.NewEntry()
	name.SetPlaceHolder("stage")
	name.SetText(profile.Name)
	name.TextStyle.Monospace = true

	what := "the profile " + profile.Name
	vars := u.newVarsEditor(profile.Name, what, "Add variable", profile.Vars)
	endpoints := u.newVarsEditorWith(profile.Name, what, "Add endpoint", true, profile.Endpoints)

	head := []fyne.CanvasObject{field("Name", name)}

	if kept := profileKept(profile); kept != "" {
		head = append(head, note(kept))
	}

	if cfg.Error != "" {
		head = append(head, warningLabel(sentence(cfg.Error), false))
	}

	said := newSaid()

	sections := []fyne.CanvasObject{
		back,
		kit.Heading(desktop.ProfileTitle(id)),
		kit.Card(nil, head...),
		kit.Section("Variables", profileVarsNote, vars.obj),
		kit.Section("API endpoints", profileEndpointsNote, endpoints.obj),
	}

	var remove *kit.Button

	if found {
		remove = kit.NewButton(removeProfileLabel, kit.ButtonDanger, func() {
			u.Confirm("Remove the profile "+profile.Name+"?",
				"An env file that names it stops resolving.", "Remove", func() {
					u.Go(func() {
						_, err := u.host.Tools().DeleteSecretsProfile(profile.Name)

						u.do(func() {
							if err != nil {
								setSaid(said, sentence(err.Error()))

								return
							}

							u.navigate(list)
						})
					})
				})
		})
	}

	cancel := kit.NewButton("Cancel", kit.ButtonSecondary, func() { u.navigate(list) })

	var save *kit.Button

	save = kit.NewButton("Save", kit.ButtonPrimary, func() {
		p := frontend.SecretsProfile{
			Name:      strings.TrimSpace(name.Text),
			Vars:      vars.values(),
			Endpoints: endpoints.values(),
		}

		save.Disable()
		setSaid(said, "")

		u.Go(func() {
			_, err := u.host.Tools().SaveSecretsProfile(profile.Name, p)

			u.do(func() {
				if err != nil {
					save.Enable()
					setSaid(said, sentence(err.Error()))

					return
				}

				u.navigate(list)
			})

			if err == nil {
				u.toast("Saved.")
			}
		})
	})

	return editorPage(editorFooter(remove, cancel, save, said), sections...)
}

// profileKept is what else a profile sets, which this page draws and does
// not edit.
func profileKept(p frontend.SecretsProfile) string {
	var parts []string

	if p.VaultAddr != "" {
		parts = append(parts, "Vault at "+p.VaultAddr)
	}

	if p.APITemplate != "" {
		parts = append(parts, "api:// template "+p.APITemplate)
	}

	if len(parts) == 0 {
		return ""
	}

	return "Also sets " + strings.Join(parts, " and ") + ", kept as written in profiles.yaml."
}
