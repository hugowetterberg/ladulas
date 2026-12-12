package credimport

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/hugowetterberg/ladulas/internal/toolrules"
	"github.com/hugowetterberg/ladulas/pkg/storepb"
)

// importDocat brings in the holder's rules, published commands, MCP servers
// and OAuth tokens. The rule engine and the broker are docat's own code, so
// the files come across as they are. The audit log stays where it is, closed;
// a new one starts.
func importDocat(src *Sources, t Target, rec *storepb.CredentialImport) error {
	hpc := filepath.Join(src.DocatDir, "hpc")

	if err := importDocatRules(filepath.Join(hpc, "rules.json"), t, rec); err != nil {
		return err
	}

	for _, name := range []string{"commands.json", "mcp.json"} {
		if err := copyIfAbsent(filepath.Join(hpc, name), t.BrokerDir, rec,
			"docat's "+name); err != nil {
			return err
		}
	}

	if err := importDocatTokens(filepath.Join(hpc, "tokens"), t, rec); err != nil {
		return err
	}

	if err := listDocatPairings(src.DocatDir, rec); err != nil {
		return err
	}

	return nil
}

func importDocatRules(path string, t Target, rec *storepb.CredentialImport) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}

	// A rule file that does not parse is left where it is, and said so: it is
	// not a reason to hold back the rest of docat's state.
	file, problem := parseRules(data)
	if problem != "" {
		rec.Left = append(rec.Left, "docat's rules.json, which does not parse: "+problem)

		return nil
	}

	if t.Tools == nil {
		return errors.New("there is no tool rule store to import docat's rules into")
	}

	existing := t.Tools.Rules()
	imported := 0

	for _, rule := range file.Rules {
		if slices.ContainsFunc(existing, func(r toolrules.Rule) bool { return r.ID == rule.ID }) {
			rec.Left = append(rec.Left, "docat rule "+rule.ID+": a rule with that id is already in the tool rules")

			continue
		}

		if err := t.Tools.Save(rule, t.Now()); err != nil {
			rec.Left = append(rec.Left, "docat rule "+rule.ID+": "+err.Error())

			continue
		}

		imported++
	}

	if imported > 0 {
		rec.Imported = append(rec.Imported, plural(imported, "docat rule", "docat rules")+
			" into "+t.Tools.Path())
	}

	return nil
}

func parseRules(data []byte) (toolrules.File, string) {
	var file toolrules.File

	if err := json.Unmarshal(data, &file); err != nil {
		return toolrules.File{}, err.Error()
	}

	return file, ""
}

func importDocatTokens(dir string, t Target, rec *storepb.CredentialImport) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("read %s: %w", dir, err)
	}

	for _, entry := range entries {
		server, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || entry.IsDir() {
			continue
		}

		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return fmt.Errorf("read the token for %s: %w", server, err)
		}

		if !json.Valid(data) {
			rec.Left = append(rec.Left, "the OAuth token for "+server+", which is not JSON")

			continue
		}

		written, err := t.Vault.PutBrokerToken(server, data, false)
		if err != nil {
			return fmt.Errorf("store the token for %s: %w", server, err)
		}

		if written {
			rec.Imported = append(rec.Imported, "the OAuth token for "+server+" into the store")
		} else {
			rec.Left = append(rec.Left, "the OAuth token for "+server+": the store has one")
		}
	}

	return nil
}

// listDocatPairings names the machines docat was paired with. Its trust was
// in tailcat node keys, which are not Ladulås identities, so none of it
// carries over; the list is what the re-pairing works from.
func listDocatPairings(dir string, rec *storepb.CredentialImport) error {
	var cpcs struct {
		CPCs map[string]json.RawMessage `json:"cpcs"`
	}

	if err := readJSONIfPresent(filepath.Join(dir, "hpc", "cpcs.json"), &cpcs); err != nil {
		return err
	}

	for _, name := range sortedKeys(cpcs.CPCs) {
		rec.OldPairings = append(rec.OldPairings, "docat CPC "+name+" (an agent machine)")
	}

	var peers struct {
		Peers []struct {
			Name string `json:"name"`
		} `json:"peers"`
	}

	if err := readJSONIfPresent(filepath.Join(dir, "cpc", "peers.json"), &peers); err != nil {
		return err
	}

	for _, peer := range peers.Peers {
		rec.OldPairings = append(rec.OldPairings, "docat HPC "+peer.Name+" (a trusted machine)")
	}

	if _, err := os.Stat(filepath.Join(dir, "hpc")); err == nil {
		rec.Left = append(rec.Left, "docat's audit log, closed where it is; a new one starts")
	}

	return nil
}

func readJSONIfPresent(path string, v any) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}

	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}

	return nil
}
