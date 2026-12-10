package githold

import (
	"slices"
	"strings"

	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// ConfigChanges lists the keys a .git/config update adds, changes or
// removes, each marked when git runs what it names. A key set more than once
// is compared as all its values joined, in order.
//
// The parser is deliberately small: sections, subsections, key = value, and
// comments. It reads what the card shows, not what git will do; the diff
// beside it is the whole of the update, and a file this misreads still has
// its diff on the card.
func ConfigChanges(oldText, newText string) []*ladulasv1.GitConfigChange {
	before, after := parseConfig(oldText), parseConfig(newText)

	keys := make([]string, 0, len(before)+len(after))

	for k := range before {
		keys = append(keys, k)
	}

	for k := range after {
		if _, ok := before[k]; !ok {
			keys = append(keys, k)
		}
	}

	slices.Sort(keys)

	var out []*ladulasv1.GitConfigChange

	for _, k := range keys {
		o, n := strings.Join(before[k], "\n"), strings.Join(after[k], "\n")
		if o == n && len(before[k]) == len(after[k]) {
			continue
		}

		out = append(out, &ladulasv1.GitConfigChange{
			Key:           k,
			OldValue:      o,
			NewValue:      n,
			RunsSomething: RunsSomething(k),
		})
	}

	return out
}

// RunsSomething reports whether a config key names something git runs, or
// moves where git looks for something it runs.
func RunsSomething(key string) bool {
	key = strings.ToLower(key)

	switch key {
	case "core.sshcommand", "core.fsmonitor", "core.hookspath", "core.editor",
		"core.pager", "core.askpass", "credential.helper", "diff.external",
		"gpg.program", "gpg.ssh.program", "gpg.x509.program", "sequence.editor",
		"include.path", "uploadpack.packobjectshook", "protocol.allow":
		return true
	}

	section, rest, _ := strings.Cut(key, ".")
	name := rest

	if i := strings.LastIndex(rest, "."); i >= 0 {
		name = rest[i+1:]
	}

	switch section {
	case "alias", "filter":
		return true
	case "includeif":
		return name == "path"
	case "diff":
		return name == "textconv" || name == "command"
	case "merge":
		return name == "driver"
	case "credential":
		return name == "helper"
	case "pager":
		return true
	}

	return false
}

// parseConfig reads a git config file's keys, lowercased as git compares
// them except for the subsection, which is case-sensitive.
func parseConfig(text string) map[string][]string {
	out := map[string][]string{}
	section := ""

	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)

		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}

		if line[0] == '[' {
			end := strings.IndexByte(line, ']')
			if end < 0 {
				continue
			}

			header := line[1:end]
			name, sub, quoted := strings.Cut(header, " ")
			section = strings.ToLower(strings.TrimSpace(name))

			// The old [section.subsection] form is already the key's
			// prefix, lowercased.
			if quoted {
				sub = strings.Trim(strings.TrimSpace(sub), `"`)
				section += "." + sub
			}

			// A key on the same line as its header.
			line = strings.TrimSpace(line[end+1:])
			if line == "" {
				continue
			}
		}

		key, value, hasValue := strings.Cut(line, "=")
		key = strings.ToLower(strings.TrimSpace(key))
		value = strings.TrimSpace(value)

		if !hasValue {
			value = "true"
		}

		if section != "" {
			key = section + "." + key
		}

		out[key] = append(out[key], value)
	}

	return out
}
