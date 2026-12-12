package toolrules

import (
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"time"

	// Registers the "sqlite" driver: modernc's, pure Go.
	_ "modernc.org/sqlite"
)

// The rules database (decision BP).
//
// One row per rule, with its fields as columns so that `sqlite3` shows what
// is there, and a MAC over those columns under a key derived from the data
// key. The read-only setting is a signed row of its own. A third signed row,
// the manifest, lists the rules in force in their order with each one's MAC:
// a per-row MAC proves a row was written by ladulasd, and only the manifest
// says it is still meant to be there — without it, deleting a deny row, or
// putting back an allow row a person had deleted, would verify.

const rulesSchema = `
CREATE TABLE IF NOT EXISTS rules (
	id       TEXT PRIMARY KEY,
	position INTEGER NOT NULL,
	match    TEXT    NOT NULL,
	class    TEXT    NOT NULL DEFAULT '',
	effect   TEXT    NOT NULL DEFAULT '',
	reason   TEXT    NOT NULL DEFAULT '',
	expires  INTEGER,
	mac      BLOB    NOT NULL
);
CREATE TABLE IF NOT EXISTS settings (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL,
	mac   BLOB NOT NULL
);
`

const (
	settingReadOnly = "read_only_auto_approve"
	settingManifest = "manifest"
)

type rulesDB struct {
	db *sql.DB
}

func openRulesDB(path string) (*rulesDB, error) {
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(10000)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(FULL)")

	db, err := sql.Open("sqlite", "file:"+path+"?"+q.Encode())
	if err != nil {
		return nil, fmt.Errorf("open the tool rules: %w", err)
	}

	db.SetMaxOpenConns(1)

	if _, err := db.Exec(rulesSchema); err != nil {
		return nil, errors.Join(fmt.Errorf("open the tool rules %s: %w", path, err), db.Close())
	}

	for _, name := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.Chmod(name, 0o600); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, errors.Join(fmt.Errorf("make the tool rules private: %w", err), db.Close())
		}
	}

	return &rulesDB{db: db}, nil
}

func (d *rulesDB) close() error {
	if err := d.db.Close(); err != nil {
		return fmt.Errorf("close the tool rules: %w", err)
	}

	return nil
}

// row is a rule as its columns hold it.
type row struct {
	id       string
	position int
	match    string
	class    string
	effect   string
	reason   string
	expires  sql.NullInt64
	mac      []byte
}

func rowOf(rule Rule, position int) (row, error) {
	match, err := json.Marshal(rule.Match)
	if err != nil {
		return row{}, fmt.Errorf("encode rule %q: %w", rule.ID, err)
	}

	r := row{
		id:       rule.ID,
		position: position,
		match:    string(match),
		class:    string(rule.Class),
		effect:   string(rule.Effect),
		reason:   rule.Reason,
	}

	if rule.Expires != nil {
		r.expires = sql.NullInt64{Int64: rule.Expires.UnixNano(), Valid: true}
	}

	return r, nil
}

func (r row) rule(origin string) (Rule, error) {
	rule := Rule{
		ID:     r.id,
		Class:  Class(r.class),
		Effect: Effect(r.effect),
		Reason: r.reason,
		Source: SourceOperator,
		Origin: origin,
	}

	if err := json.Unmarshal([]byte(r.match), &rule.Match); err != nil {
		return Rule{}, fmt.Errorf("decode rule %q: %w", r.id, err)
	}

	if r.expires.Valid {
		at := time.Unix(0, r.expires.Int64).UTC()
		rule.Expires = &at
	}

	return rule, nil
}

// fields is the encoding a row's MAC is over: every column but its position
// and the MAC itself, each prefixed with its length so that no two rows
// encode alike. The position is the manifest's to sign, as the order of the
// set rather than a property of one rule.
func (r row) fields() []byte {
	expires := ""
	if r.expires.Valid {
		expires = strconv.FormatInt(r.expires.Int64, 10)
	}

	return encode("rule", r.id, r.match, r.class, r.effect, r.reason, expires)
}

func encode(parts ...string) []byte {
	var out []byte

	for _, p := range parts {
		out = binary.BigEndian.AppendUint32(out, uint32(len(p))) //nolint:gosec // a rule's fields are nowhere near 4 GiB
		out = append(out, p...)
	}

	return out
}

func sign(key, data []byte) []byte {
	m := hmac.New(sha256.New, key)
	m.Write(data)

	return m.Sum(nil)
}

func verify(key, data, mac []byte) bool {
	return hmac.Equal(sign(key, data), mac)
}

func settingFields(name, value string) []byte {
	return encode("setting", name, value)
}

// manifest is the signed list of the rules in force.
type manifest struct {
	Rules   []manifestEntry `json:"rules"`
	Setting string          `json:"setting"`
}

type manifestEntry struct {
	ID  string `json:"id"`
	MAC string `json:"mac"`
}

// loaded is what a load found.
type loaded struct {
	rules      []Rule
	readOnly   bool
	problems   []Problem
	failClosed []string
}

// report records a problem; rule is the row a person can remove to clear
// it, empty when there is none.
func (l *loaded) report(rule, text string) {
	l.problems = append(l.problems, Problem{Rule: rule, Text: text})
}

// load reads every row and believes what verifies.
//
// A row whose MAC does not verify is not a rule: it is reported and never
// evaluated, and if its effect column says deny, evaluation fails closed. A
// row that verifies but that the manifest does not list is reported and not
// in force — it was written by ladulasd once, and put back by something
// else. A rule the manifest lists that is not there is reported. Any of
// these makes the set not intact, and an unintact set allows nothing
// (Store.Evaluate). A manifest that is missing or does not verify leaves
// every row that does verify in force, so that the deny rules keep denying,
// and the set not intact.
func (d *rulesDB) load(key []byte, origin string) (loaded, error) {
	var out loaded

	rows, err := d.readRows()
	if err != nil {
		return out, err
	}

	settings, err := d.readSettings()
	if err != nil {
		return out, err
	}

	var (
		list       *manifest
		manifestOK bool
	)

	if m, ok := settings[settingManifest]; ok {
		if verify(key, settingFields(settingManifest, m.value), m.mac) {
			var parsed manifest
			if err := json.Unmarshal([]byte(m.value), &parsed); err == nil {
				list, manifestOK = &parsed, true
			}
		}

		if !manifestOK {
			out.report("", "the list of rules in force does not verify, so which rules belong is not known")
		}
	} else if len(rows) > 0 || len(settings) > 0 {
		out.report("", "there are rules and no signed list of them, so which rules belong is not known")
	}

	if s, ok := settings[settingReadOnly]; ok {
		switch {
		case !verify(key, settingFields(settingReadOnly, s.value), s.mac):
			out.report("", "the read-only setting does not verify, so it is off")
		case manifestOK && list.Setting != hex.EncodeToString(s.mac):
			out.report("", "the read-only setting is not the one the list of rules was signed with, so it is off")
		default:
			out.readOnly = s.value == "true"
		}
	}

	verified := map[string]Rule{}
	macs := map[string]string{}

	var order []string

	for _, r := range rows {
		if !verify(key, r.fields(), r.mac) {
			out.report(r.id, fmt.Sprintf(
				"rule %s does not verify: it was changed outside ladulasd, and is not in force", r.id))

			if r.effect == string(EffectDeny) {
				out.failClosed = append(out.failClosed, r.id)
			}

			continue
		}

		rule, err := r.rule(origin)
		if err == nil {
			err = rule.Validate()
		}

		if err != nil {
			out.report(r.id, fmt.Sprintf("rule %s: %v", r.id, err))

			continue
		}

		verified[r.id] = rule
		macs[r.id] = hex.EncodeToString(r.mac)
		order = append(order, r.id)
	}

	if !manifestOK {
		for _, id := range order {
			out.rules = append(out.rules, verified[id])
		}

		return out, nil
	}

	listed := map[string]bool{}

	for _, entry := range list.Rules {
		listed[entry.ID] = true

		rule, ok := verified[entry.ID]

		switch {
		case !ok:
			if !rowExists(rows, entry.ID) {
				out.report("", fmt.Sprintf("rule %s was removed outside ladulasd", entry.ID))
			}
		case macs[entry.ID] != entry.MAC:
			out.report(entry.ID, fmt.Sprintf(
				"rule %s is an older version than the one in force, put back outside ladulasd; it is not in force",
				entry.ID))
		default:
			out.rules = append(out.rules, rule)
		}
	}

	for _, id := range order {
		if !listed[id] {
			out.report(id, fmt.Sprintf(
				"rule %s is not one of the rules in force: it was put back outside ladulasd, and is not in force", id))
		}
	}

	return out, nil
}

func rowExists(rows []row, id string) bool {
	for _, r := range rows {
		if r.id == id {
			return true
		}
	}

	return false
}

func (d *rulesDB) readRows() ([]row, error) {
	rs, err := d.db.Query(`SELECT id, position, match, class, effect, reason, expires, mac
		FROM rules ORDER BY position, id`)
	if err != nil {
		return nil, fmt.Errorf("read the tool rules: %w", err)
	}

	defer func() {
		_ = rs.Close()
	}()

	var rows []row

	for rs.Next() {
		var r row
		if err := rs.Scan(&r.id, &r.position, &r.match, &r.class, &r.effect,
			&r.reason, &r.expires, &r.mac); err != nil {
			return nil, fmt.Errorf("read the tool rules: %w", err)
		}

		rows = append(rows, r)
	}

	if err := rs.Err(); err != nil {
		return nil, fmt.Errorf("read the tool rules: %w", err)
	}

	return rows, nil
}

type setting struct {
	value string
	mac   []byte
}

func (d *rulesDB) readSettings() (map[string]setting, error) {
	rs, err := d.db.Query(`SELECT key, value, mac FROM settings`)
	if err != nil {
		return nil, fmt.Errorf("read the tool rules' settings: %w", err)
	}

	defer func() {
		_ = rs.Close()
	}()

	out := map[string]setting{}

	for rs.Next() {
		var (
			name string
			s    setting
		)

		if err := rs.Scan(&name, &s.value, &s.mac); err != nil {
			return nil, fmt.Errorf("read the tool rules' settings: %w", err)
		}

		out[name] = s
	}

	if err := rs.Err(); err != nil {
		return nil, fmt.Errorf("read the tool rules' settings: %w", err)
	}

	return out, nil
}

// replace writes the rules in force in one transaction: the rows of the
// rules that were in force are removed, the new ones written and signed, and
// the setting and the manifest signed over them. Rows the last load did not
// believe are not touched.
func (d *rulesDB) replace(key []byte, before, after []Rule, readOnly bool) error {
	tx, err := d.db.Begin()
	if err != nil {
		return fmt.Errorf("write the tool rules: %w", err)
	}

	defer func() {
		_ = tx.Rollback()
	}()

	for _, rule := range before {
		if _, err := tx.Exec(`DELETE FROM rules WHERE id = ?`, rule.ID); err != nil {
			return fmt.Errorf("write the tool rules: %w", err)
		}
	}

	var list manifest

	for i, rule := range after {
		r, err := rowOf(rule, i)
		if err != nil {
			return err
		}

		r.mac = sign(key, r.fields())

		if _, err := tx.Exec(`INSERT OR REPLACE INTO rules
			(id, position, match, class, effect, reason, expires, mac)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			r.id, r.position, r.match, r.class, r.effect, r.reason, r.expires, r.mac); err != nil {
			return fmt.Errorf("write rule %q: %w", rule.ID, err)
		}

		list.Rules = append(list.Rules, manifestEntry{ID: r.id, MAC: hex.EncodeToString(r.mac)})
	}

	value := strconv.FormatBool(readOnly)
	settingMAC := sign(key, settingFields(settingReadOnly, value))
	list.Setting = hex.EncodeToString(settingMAC)

	if err := putSetting(tx, settingReadOnly, value, settingMAC); err != nil {
		return err
	}

	if list.Rules == nil {
		list.Rules = []manifestEntry{}
	}

	body, err := json.Marshal(list)
	if err != nil {
		return fmt.Errorf("encode the list of rules: %w", err)
	}

	if err := putSetting(tx, settingManifest, string(body),
		sign(key, settingFields(settingManifest, string(body)))); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("write the tool rules: %w", err)
	}

	return nil
}

func putSetting(tx *sql.Tx, name, value string, mac []byte) error {
	if _, err := tx.Exec(`INSERT OR REPLACE INTO settings (key, value, mac) VALUES (?, ?, ?)`,
		name, value, mac); err != nil {
		return fmt.Errorf("write the tool rules' %s: %w", name, err)
	}

	return nil
}

// deleteRow removes a row whatever it holds, for clearing one the load did
// not believe. It reports whether there was one.
func (d *rulesDB) deleteRow(id string) (bool, error) {
	res, err := d.db.Exec(`DELETE FROM rules WHERE id = ?`, id)
	if err != nil {
		return false, fmt.Errorf("delete rule %q: %w", id, err)
	}

	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("delete rule %q: %w", id, err)
	}

	return n > 0, nil
}
