// Package rules is sync's rule engine: ignore and demotion rules in
// gitignore syntax, layered as a built-in defaults layer below three
// database tiers (global, per parent folder, per project).
//
// Every tier matches paths relative to the project root, so an anchored
// global rule "/build" means the build directory at the top of every
// project. Within and across layers the last matching rule wins, as in
// gitignore, with the layers ordered defaults, global, parent, project. That
// is what lets a project rule "!node_modules/" re-include a dependency tree
// the defaults ignore.
//
// As in git, a path inside an excluded directory is excluded whatever later
// rules say about the path itself: the directory is never walked.
package rules

import (
	"errors"
	"fmt"
	"path"
	"strings"
)

// ErrBadPattern is returned for a pattern ladulas-sync cannot parse.
var ErrBadPattern = errors.New("bad rule pattern")

// Pattern is one parsed gitignore-syntax line.
type Pattern struct {
	// Source is the line as written.
	Source string
	// Negate is set for "!pattern": a match re-includes the path.
	Negate bool
	// DirOnly is set for "pattern/": it only matches directories.
	DirOnly bool

	// segs are the slash-separated parts to match against the path's
	// components. "**" matches any number of components.
	segs []string
}

// ParsePattern parses one gitignore-syntax line. Blank lines and comments
// are an error here, since a rule is always a single pattern; use
// ParseLines for a whole file.
func ParsePattern(line string) (Pattern, error) {
	p := Pattern{Source: line}

	s := trimTrailingSpace(line)
	if s == "" || strings.HasPrefix(s, "#") {
		return Pattern{}, fmt.Errorf("%w: %q is blank or a comment",
			ErrBadPattern, line)
	}

	if strings.HasPrefix(s, "!") {
		p.Negate = true
		s = s[1:]
	} else if strings.HasPrefix(s, `\!`) || strings.HasPrefix(s, `\#`) {
		s = s[1:]
	}

	if strings.HasSuffix(s, "/") {
		p.DirOnly = true
		s = strings.TrimRight(s, "/")
	}

	if s == "" {
		return Pattern{}, fmt.Errorf("%w: %q matches nothing", ErrBadPattern, line)
	}

	// A pattern with a slash anywhere but at the end is relative to the
	// project root; one without matches a name at any depth.
	anchored := strings.Contains(s, "/")
	s = strings.TrimPrefix(s, "/")

	segs := strings.Split(s, "/")
	if !anchored {
		segs = append([]string{"**"}, segs...)
	}

	for i, seg := range segs {
		switch {
		case seg == "":
			return Pattern{}, fmt.Errorf("%w: %q has an empty component",
				ErrBadPattern, line)
		case seg == "**":
			continue
		case strings.Contains(seg, "**"):
			// Like git, "**" inside a component is just two stars.
			seg = strings.ReplaceAll(seg, "**", "*")
		}

		seg = convertBrackets(seg)

		_, err := path.Match(seg, "")
		if err != nil {
			return Pattern{}, fmt.Errorf("%w: %q: %w", ErrBadPattern, line, err)
		}

		segs[i] = seg
	}

	p.segs = segs

	return p, nil
}

// ParseLines parses gitignore-formatted text, skipping blank lines and
// comments.
func ParseLines(text string) ([]Pattern, error) {
	var out []Pattern

	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSuffix(line, "\r")

		t := trimTrailingSpace(line)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}

		p, err := ParsePattern(line)
		if err != nil {
			return nil, err
		}

		out = append(out, p)
	}

	return out, nil
}

// trimTrailingSpace drops trailing spaces unless they are escaped with a
// backslash, as gitignore does.
func trimTrailingSpace(s string) string {
	for strings.HasSuffix(s, " ") && !strings.HasSuffix(s, `\ `) {
		s = s[:len(s)-1]
	}

	return s
}

// convertBrackets turns gitignore's "[!...]" negated class into the
// "[^...]" that path.Match understands.
func convertBrackets(seg string) string {
	var b strings.Builder

	escaped := false

	for i := 0; i < len(seg); i++ {
		c := seg[i]

		b.WriteByte(c)

		switch {
		case escaped:
			escaped = false
		case c == '\\':
			escaped = true
		case c == '[' && i+1 < len(seg) && seg[i+1] == '!':
			b.WriteByte('^')

			i++
		}
	}

	return b.String()
}

// Match reports whether the pattern matches a slash-separated path
// relative to the project root. isDir says whether the path is a directory.
func (p Pattern) Match(rel string, isDir bool) bool {
	if p.DirOnly && !isDir {
		return false
	}

	return matchSegs(p.segs, strings.Split(rel, "/"))
}

func matchSegs(pat, name []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			rest := pat[1:]
			// A trailing "**" matches everything inside, but not
			// the directory itself: at least one component.
			if len(rest) == 0 {
				return len(name) > 0
			}

			for i := 0; i <= len(name); i++ {
				if matchSegs(rest, name[i:]) {
					return true
				}
			}

			return false
		}

		if len(name) == 0 {
			return false
		}

		ok, _ := path.Match(pat[0], name[0])
		if !ok {
			return false
		}

		pat, name = pat[1:], name[1:]
	}

	return len(name) == 0
}

// ExactPattern returns a gitignore-syntax pattern that matches only the
// path p, relative to the root of its scope. It is how a single large file
// is approved.
func ExactPattern(p string) string {
	var sb strings.Builder

	for _, r := range p {
		switch r {
		case '\\', '*', '?', '[', ']':
			sb.WriteByte('\\')
		}

		sb.WriteRune(r)
	}

	out := sb.String()

	// Trailing spaces are dropped unless escaped.
	if strings.HasSuffix(out, " ") {
		out = strings.TrimRight(out, " ")
		out += strings.Repeat("\\ ", len(p)-len(strings.TrimRight(p, " ")))
	}

	return "/" + out
}
