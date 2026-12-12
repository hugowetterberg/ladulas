package resolve

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"
)

// Editing a profile from a screen (decision BQ). profiles.yaml is ttrun's
// file, written by hand as often as by a program, so an edit is made the
// way the broker's files are edited: it starts from the file as it stands,
// changes the one profile it is about and within that profile only its
// variables and its api:// endpoints, and carries everything else through —
// other profiles, a profile's vault_addr and cache, a key a newer ttrun
// understands, the comments. A file that does not parse is refused rather
// than replaced, and the write goes through a temporary file and a rename.

// ErrProfilesUnreadable is a profiles file that exists and does not parse.
var ErrProfilesUnreadable = errors.New("profiles.yaml does not parse; fix it by hand before saving from here")

// ErrProfileTaken is a new profile whose name is already used.
var ErrProfileTaken = errors.New("a profile with that name exists already")

// ErrNoProfile is an edit or a delete of a profile that is not there.
var ErrNoProfile = errors.New("there is no profile with that name")

// ProfileEdit is what a screen edits of a profile: its variables, as written
// in the file (references, not what they resolve to), and its api://
// endpoint overrides.
type ProfileEdit struct {
	Variables    map[string]string
	APIEndpoints map[string]string
}

// PutProfile writes the profile called name, replacing the one called
// previous (renaming it when the two differ). An empty previous is a new
// profile, and a taken name refuses it.
func PutProfile(dir, previous, name string, edit ProfileEdit) error {
	if err := validProfileName(name); err != nil {
		return err
	}

	for v := range edit.Variables {
		if v == "" || strings.ContainsAny(v, "= \t\n") {
			return fmt.Errorf("%q is not a usable variable name", v)
		}
	}

	for e := range edit.APIEndpoints {
		if e == "" || strings.IndexFunc(e, unicode.IsSpace) >= 0 {
			return fmt.Errorf("%q is not a usable api:// name", e)
		}
	}

	return editProfiles(dir, func(top *yaml.Node) error {
		var body *yaml.Node

		switch i := mappingIndex(top, previous); {
		case previous == "":
			if mappingIndex(top, name) >= 0 {
				return fmt.Errorf("%w: %s", ErrProfileTaken, name)
			}

			body = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			top.Content = append(top.Content, scalar(name), body)
		case i < 0:
			return fmt.Errorf("%w: %s", ErrNoProfile, previous)
		default:
			if name != previous && mappingIndex(top, name) >= 0 {
				return fmt.Errorf("%w: %s", ErrProfileTaken, name)
			}

			top.Content[i].Value = name
			body = top.Content[i+1]

			if body.Kind != yaml.MappingNode {
				// A profile written as null or an empty scalar.
				*body = yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			}
		}

		setMapping(body, "variables", edit.Variables)

		config := child(body, "config")
		if config == nil && len(edit.APIEndpoints) > 0 {
			config = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			body.Content = append(body.Content, scalar("config"), config)
		}

		if config != nil {
			if config.Kind != yaml.MappingNode {
				return fmt.Errorf("%w (%s's config is not a mapping)", ErrProfilesUnreadable, name)
			}

			setMapping(config, "api_endpoints", edit.APIEndpoints)

			if len(config.Content) == 0 {
				removeKey(body, "config")
			}
		}

		return nil
	})
}

// DeleteProfile removes the profile called name.
func DeleteProfile(dir, name string) error {
	return editProfiles(dir, func(top *yaml.Node) error {
		if mappingIndex(top, name) < 0 {
			return fmt.Errorf("%w: %s", ErrNoProfile, name)
		}

		removeKey(top, name)

		return nil
	})
}

func validProfileName(name string) error {
	switch {
	case name == "":
		return errors.New("a profile needs a name")
	case strings.IndexFunc(name, unicode.IsSpace) >= 0:
		return errors.New("a profile's name has no spaces in it")
	}

	return nil
}

// editProfiles reads profiles.yaml as a node tree, hands fn its top-level
// mapping, and writes the result back. A missing file starts empty.
func editProfiles(dir string, fn func(top *yaml.Node) error) error {
	path := ProfilesPath(dir)

	var doc yaml.Node

	data, err := os.ReadFile(path)

	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return fmt.Errorf("read profiles: %w", err)
	default:
		if err := yaml.Unmarshal(data, &doc); err != nil {
			return fmt.Errorf("%w (%w)", ErrProfilesUnreadable, err)
		}
	}

	if doc.Kind == 0 {
		doc = yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}}
	}

	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 {
		return ErrProfilesUnreadable
	}

	top := doc.Content[0]

	// A file holding nothing but a comment, or null, is no profiles.
	if top.Kind == yaml.ScalarNode && (top.Tag == "!!null" || top.Value == "") {
		top.Kind, top.Tag, top.Value = yaml.MappingNode, "!!map", ""
	}

	if top.Kind != yaml.MappingNode {
		return fmt.Errorf("%w (the top is not a mapping of profiles)", ErrProfilesUnreadable)
	}

	if err := fn(top); err != nil {
		return err
	}

	var buf bytes.Buffer

	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)

	if err := enc.Encode(&doc); err != nil {
		return fmt.Errorf("encode profiles: %w", err)
	}

	if err := enc.Close(); err != nil {
		return fmt.Errorf("encode profiles: %w", err)
	}

	return writeFileAtomic(path, buf.Bytes())
}

// mappingIndex is the index of key's key node in a mapping, or -1.
func mappingIndex(m *yaml.Node, key string) int {
	if key == "" {
		return -1
	}

	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return i
		}
	}

	return -1
}

func child(m *yaml.Node, key string) *yaml.Node {
	if i := mappingIndex(m, key); i >= 0 {
		return m.Content[i+1]
	}

	return nil
}

func removeKey(m *yaml.Node, key string) {
	if i := mappingIndex(m, key); i >= 0 {
		m.Content = slices.Delete(m.Content, i, i+2)
	}
}

func scalar(value string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value}
}

// setMapping puts values under key in m, sorted, keeping the comment on a
// key that stays, or removes key when there are none.
func setMapping(m *yaml.Node, key string, values map[string]string) {
	if len(values) == 0 {
		removeKey(m, key)

		return
	}

	old := child(m, key)

	next := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}

	for _, name := range slices.Sorted(maps.Keys(values)) {
		k := scalar(name)

		if old != nil && old.Kind == yaml.MappingNode {
			if i := mappingIndex(old, name); i >= 0 {
				k.HeadComment = old.Content[i].HeadComment
				k.LineComment = old.Content[i+1].LineComment
			}
		}

		next.Content = append(next.Content, k, scalar(values[name]))
	}

	if old != nil {
		next.HeadComment, next.LineComment, next.FootComment = old.HeadComment, old.LineComment, old.FootComment
		*old = *next

		return
	}

	m.Content = append(m.Content, scalar(key), next)
}

// writeFileAtomic writes data through a temporary file beside path, synced
// and renamed into place, readable by this user only, as the broker's
// configuration writes are.
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}

	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}

	name := tmp.Name()

	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Chmod(0o600)
	}

	if err == nil {
		err = tmp.Sync()
	}

	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}

	if err == nil {
		err = os.Rename(name, path)
	}

	if err != nil {
		_ = os.Remove(name)

		return fmt.Errorf("write %s: %w", path, err)
	}

	return nil
}
