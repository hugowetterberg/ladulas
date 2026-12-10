package replica

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// tree is where the replica keeps its files: <root>/<folder ID>/<project>/
// <path>. Nothing but the replica writes there, and it never makes a
// symlink, so a path that passes check cannot leave the root.
type tree struct {
	root string
}

// tempPrefix marks a file being received. The replica lists files from its
// index, never from the directory, so one left by a crash is never shown.
const tempPrefix = ".ladulas-replica-"

// checkName refuses a folder ID or project name that is not one plain path
// component.
func checkName(kind, name string) error {
	if name == "" || name == "." || name == ".." ||
		strings.ContainsAny(name, "/\\\x00") {
		return fmt.Errorf("replica: bad %s %q", kind, name)
	}

	return nil
}

// checkPath refuses a file path a filter would not match for reasons other
// than its name: not clean, not relative, inside .git.
func checkPath(p string) error {
	if !(Filter{Full: true}).Matches(p) || strings.ContainsAny(p, "\\\x00") {
		return fmt.Errorf("replica: bad path %q", p)
	}

	return nil
}

func (t tree) projectDir(folderID, project string) (string, error) {
	err := checkName("folder ID", folderID)
	if err == nil {
		err = checkName("project name", project)
	}

	if err != nil {
		return "", err
	}

	return filepath.Join(t.root, folderID, project), nil
}

func (t tree) file(folderID, project, p string) (string, error) {
	dir, err := t.projectDir(folderID, project)
	if err != nil {
		return "", err
	}

	err = checkPath(p)
	if err != nil {
		return "", err
	}

	return filepath.Join(dir, filepath.FromSlash(p)), nil
}

// create opens a temporary file beside where a path's content goes.
func (t tree) create(folderID, project, p string) (*os.File, string, error) {
	dst, err := t.file(folderID, project, p)
	if err != nil {
		return nil, "", err
	}

	err = os.MkdirAll(filepath.Dir(dst), 0o700)
	if err != nil {
		return nil, "", fmt.Errorf("replica: make directory: %w", err)
	}

	f, err := os.CreateTemp(filepath.Dir(dst), tempPrefix+"*")
	if err != nil {
		return nil, "", fmt.Errorf("replica: create file: %w", err)
	}

	return f, dst, nil
}

// commit puts a received file in place with the source's modification time.
func commit(f *os.File, dst string, mtimeNS int64) error {
	tmp := f.Name()

	err := f.Close()
	if err != nil {
		_ = os.Remove(tmp)

		return fmt.Errorf("replica: close file: %w", err)
	}

	mtime := time.Unix(0, mtimeNS)

	err = os.Chtimes(tmp, mtime, mtime)
	if err != nil {
		_ = os.Remove(tmp)

		return fmt.Errorf("replica: set modification time: %w", err)
	}

	err = os.Rename(tmp, dst)
	if err != nil {
		_ = os.Remove(tmp)

		return fmt.Errorf("replica: put file in place: %w", err)
	}

	return nil
}

func discard(f *os.File) {
	_ = f.Close()
	_ = os.Remove(f.Name())
}

// remove deletes a file and the directories it leaves empty, up to the
// project's own.
func (t tree) remove(folderID, project, p string) error {
	dst, err := t.file(folderID, project, p)
	if err != nil {
		return err
	}

	err = os.Remove(dst)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("replica: remove file: %w", err)
	}

	t.removeEmpty(folderID, project, path.Dir(p))

	return nil
}

// removeEmpty removes a directory of a project and its parents, up to the
// project's own, for as long as they are empty.
func (t tree) removeEmpty(folderID, project, d string) {
	dir, _ := t.projectDir(folderID, project)

	for ; d != "." && d != "/"; d = path.Dir(d) {
		// Fails, harmlessly, on the first directory that is not empty.
		if os.Remove(filepath.Join(dir, filepath.FromSlash(d))) != nil {
			return
		}
	}
}

// removeProject deletes a project's directory whole.
func (t tree) removeProject(folderID, project string) error {
	dir, err := t.projectDir(folderID, project)
	if err != nil {
		return err
	}

	err = os.RemoveAll(dir)
	if err != nil {
		return fmt.Errorf("replica: remove project: %w", err)
	}

	return nil
}

func (t tree) read(folderID, project, p string) ([]byte, error) {
	dst, err := t.file(folderID, project, p)
	if err != nil {
		return nil, err
	}

	data, err := os.ReadFile(dst)
	if err != nil {
		return nil, fmt.Errorf("replica: read file: %w", err)
	}

	return data, nil
}
