package resolve

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// EnvEntry is one line of an env file: a variable name and the value
// expression it resolves from.
type EnvEntry struct {
	Key   string
	Value string
}

type envFileResult struct {
	entries []EnvEntry
	profile string
}

func parseEnvFileBytes(data []byte) (envFileResult, error) {
	lines := strings.Split(string(data), "\n")

	var result envFileResult

	bodyStart := 0

	// Check for front matter: YAML lines before a --- separator.
	for i, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "---" {
			fmContent := strings.Join(lines[:i], "\n")

			var fm struct {
				Profile string `yaml:"profile"`
			}

			err := yaml.Unmarshal([]byte(fmContent), &fm)
			if err != nil {
				return envFileResult{}, fmt.Errorf("parse front matter: %w", err)
			}

			result.profile = fm.Profile
			bodyStart = i + 1

			break
		}
	}

	for _, raw := range lines[bodyStart:] {
		line := strings.TrimSpace(raw)

		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return envFileResult{}, fmt.Errorf("malformed line (no '='): %q", line)
		}

		result.entries = append(result.entries, EnvEntry{Key: key, Value: value})
	}

	return result, nil
}

// References returns the {{...}} references in an env file value, in the
// order they appear and each once.
func References(value string) []string {
	var refs []string

	rest := value

	for {
		i := strings.Index(rest, "{{")
		if i == -1 {
			break
		}

		rest = rest[i+2:]

		j := strings.Index(rest, "}}")
		if j == -1 {
			break
		}

		ref := rest[:j]
		rest = rest[j+2:]

		if !slices.Contains(refs, ref) {
			refs = append(refs, ref)
		}
	}

	return refs
}

func hasLocalRefs(entries []EnvEntry) bool {
	for _, e := range entries {
		for _, ref := range References(e.Value) {
			if strings.HasPrefix(ref, "local://") {
				return true
			}
		}
	}

	return false
}

func collectVaultRefs(entries []EnvEntry) []string {
	var refs []string

	for _, e := range entries {
		for _, ref := range References(e.Value) {
			if !strings.HasPrefix(ref, "vault://") || slices.Contains(refs, ref) {
				continue
			}

			refs = append(refs, ref)
		}
	}

	return refs
}

func interpolate(value string, resolve func(string) (string, error)) (string, error) {
	var result strings.Builder

	rest := value

	for {
		openIdx := strings.Index(rest, "{{")
		if openIdx == -1 {
			result.WriteString(rest)

			break
		}

		result.WriteString(rest[:openIdx])

		rest = rest[openIdx+2:]

		closeIdx := strings.Index(rest, "}}")
		if closeIdx == -1 {
			return "", fmt.Errorf("unclosed '{{' in value: %q", value)
		}

		path := rest[:closeIdx]
		rest = rest[closeIdx+2:]

		secret, err := resolve(path)
		if err != nil {
			return "", fmt.Errorf("resolve %q: %w", path, err)
		}

		result.WriteString(secret)
	}

	return result.String(), nil
}

// findVarClose returns the index of the closing } for a ${...} expression.
// It handles quoted defaults like ${name:"value with } and \""}.
// s starts after the ${ opening.
func findVarClose(s string) int {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '}':
			return i
		case ':':
			if i+1 < len(s) && s[i+1] == '"' {
				for j := i + 2; j < len(s); j++ {
					if s[j] == '\\' && j+1 < len(s) {
						j++

						continue
					}

					if s[j] == '"' {
						if j+1 < len(s) && s[j+1] == '}' {
							return j + 1
						}

						return -1
					}
				}

				return -1
			}
		}
	}

	return -1
}

func unquoteDefault(s string) string {
	if len(s) < 2 || s[0] != '"' {
		return s
	}

	unquoted, err := strconv.Unquote(s)
	if err != nil {
		return s
	}

	return unquoted
}

func substituteVars(value string, vars map[string]string) (string, error) {
	var result strings.Builder

	rest := value

	for {
		idx := strings.Index(rest, "${")
		if idx == -1 {
			result.WriteString(rest)

			break
		}

		result.WriteString(rest[:idx])

		rest = rest[idx+2:]

		closeIdx := findVarClose(rest)
		if closeIdx == -1 {
			return "", fmt.Errorf("unclosed '${' in value: %q", value)
		}

		expr := rest[:closeIdx]
		rest = rest[closeIdx+1:]

		name, defaultVal, hasDefault := strings.Cut(expr, ":")

		val, ok := vars[name]
		if !ok {
			if !hasDefault {
				return "", fmt.Errorf("undefined variable ${%s}", name)
			}

			val = unquoteDefault(defaultVal)
		}

		result.WriteString(val)
	}

	return result.String(), nil
}

func substituteEntryVars(entries []EnvEntry, vars map[string]string) ([]EnvEntry, error) {
	result := make([]EnvEntry, len(entries))

	for i, e := range entries {
		val, err := substituteVars(e.Value, vars)
		if err != nil {
			return nil, fmt.Errorf("substitute %s: %w", e.Key, err)
		}

		result[i] = EnvEntry{Key: e.Key, Value: val}
	}

	return result, nil
}
