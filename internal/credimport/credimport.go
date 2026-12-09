// Package credimport is the first-unlock import from ttrun and docat
// (decision BD): their secrets, configuration, rules and published commands,
// read in place and brought into Ladulås once.
//
// Each source is read where the old tool left it and never moved, changed or
// deleted, so the old tool can be put back if the move goes badly. What came
// across is recorded in the store, one record per source, and a source with a
// record is skipped — the import runs at every unlock and does something at
// one. It runs at the unlock rather than the start because the store is where
// the secrets land, and it is sealed until then.
//
// A source that is not there is not recorded, so a tool installed after
// Ladulås is still picked up. A source that fails part-way is not recorded
// either, and the next unlock tries again: everything it writes is written
// only where nothing is yet, so a second attempt cannot overwrite what the
// first brought in or what somebody has changed since.
package credimport

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/hugowetterberg/ladulas/internal/toolrules"
	"github.com/hugowetterberg/ladulas/pkg/keystore"
	"github.com/hugowetterberg/ladulas/pkg/storepb"
)

// The sources, by the name their records carry.
const (
	SourceTtrun = "ttrun"
	SourceDocat = "docat"
)

// Sources is where the old tools keep their state.
type Sources struct {
	// TtrunDir is ttrun's configuration directory, ~/.config/ttrun.
	TtrunDir string
	// DocatDir is docat's configuration directory, ~/.config/docat, which
	// holds hpc/ and cpc/.
	DocatDir string
	// TtrunKey returns the key ttrun's secrets.yaml is encrypted under, and
	// its id. ttrun kept it in the login keychain.
	TtrunKey func() (TtrunKey, error)
}

// Target is where the imported state goes.
type Target struct {
	Vault *keystore.Vault
	// SecretsConfigDir receives ttrun's config.json and profiles.yaml.
	SecretsConfigDir string
	// BrokerDir receives docat's commands.json and mcp.json.
	BrokerDir string
	// Tools receives docat's rules.
	Tools *toolrules.Store
	Now   func() time.Time
}

// DefaultSources are the old tools' own default locations for the user
// running this process.
func DefaultSources() (*Sources, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return nil, fmt.Errorf("find the configuration directory: %w", err)
	}

	return &Sources{
		TtrunDir: filepath.Join(dir, "ttrun"),
		DocatDir: filepath.Join(dir, "docat"),
		TtrunKey: KeyringTtrunKey,
	}, nil
}

// Run imports every source that has state and no record yet, and returns the
// records it wrote. An error names the source; the others still ran.
func Run(src *Sources, t Target) ([]*storepb.CredentialImport, error) {
	if t.Now == nil {
		t.Now = time.Now
	}

	var (
		written []*storepb.CredentialImport
		errs    []error
	)

	for _, job := range []struct {
		source string
		dir    string
		run    func(*Sources, Target, *storepb.CredentialImport) error
	}{
		{SourceTtrun, src.TtrunDir, importTtrun},
		{SourceDocat, src.DocatDir, importDocat},
	} {
		if job.dir == "" || t.Vault.CredentialImport(job.source) != nil {
			continue
		}

		if _, err := os.Stat(job.dir); errors.Is(err, fs.ErrNotExist) {
			continue
		}

		rec := &storepb.CredentialImport{Source: job.source}

		if err := job.run(src, t, rec); err != nil {
			errs = append(errs, fmt.Errorf("import from %s: %w", job.source, err))

			continue
		}

		rec.At = timestamppb.New(t.Now())

		if err := t.Vault.RecordCredentialImport(rec); err != nil {
			errs = append(errs, fmt.Errorf("record the import from %s: %w", job.source, err))

			continue
		}

		written = append(written, rec)
	}

	return written, errors.Join(errs...)
}

// copyIfAbsent copies a file into dir under the same name, unless dir has one
// already. It reports what happened in the record's words.
func copyIfAbsent(from, dir string, rec *storepb.CredentialImport, label string) error {
	data, err := os.ReadFile(from)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("read %s: %w", from, err)
	}

	to := filepath.Join(dir, filepath.Base(from))

	if _, err := os.Stat(to); err == nil {
		rec.Left = append(rec.Left, label+": "+to+" exists and was kept")

		return nil
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}

	if err := os.WriteFile(to, data, 0o600); err != nil {
		return fmt.Errorf("write %s: %w", to, err)
	}

	rec.Imported = append(rec.Imported, label+" to "+to)

	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}

	sort.Strings(keys)

	return keys
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}

	return fmt.Sprintf("%d %s", n, many)
}

// lines returns the non-blank, non-comment lines of a file, or nothing when
// it does not exist.
func lines(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}

	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}

	var out []string

	for line := range strings.SplitSeq(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		out = append(out, line)
	}

	return out, nil
}
