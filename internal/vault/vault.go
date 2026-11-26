// Package vault loads, validates and saves the local vault file.
//
// The vault is a plain YAML file that lives on the local machine only
// (default ~/.config/vaultui/vault.yaml). Nothing in this package embeds data;
// a fresh install always starts with an empty vault.
package vault

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// EnvFile overrides the vault file location.
const EnvFile = "VAULTUI_FILE"

// Entry is one saved value.
type Entry struct {
	Name   string `yaml:"name"`
	Value  string `yaml:"value"`
	Group  string `yaml:"group,omitempty"`
	Secret bool   `yaml:"secret,omitempty"`
}

// Multiline reports whether the value spans more than one line.
func (e Entry) Multiline() bool { return strings.Contains(e.Value, "\n") }

type document struct {
	Entries []Entry `yaml:"entries"`
}

// Vault is the in-memory vault bound to a file on disk.
type Vault struct {
	Path    string
	Entries []Entry
}

// ErrNotFound is returned when no entry has the requested name.
var ErrNotFound = errors.New("entry not found")

// DefaultPath returns $VAULTUI_FILE, or $XDG_CONFIG_HOME/vaultui/vault.yaml,
// or ~/.config/vaultui/vault.yaml.
func DefaultPath() (string, error) {
	if p := os.Getenv(EnvFile); p != "" {
		return p, nil
	}
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "vaultui", "vault.yaml"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "vaultui", "vault.yaml"), nil
}

// Open loads the vault at path, creating an empty one if it does not exist.
func Open(path string) (*Vault, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		v := &Vault{Path: path}
		if err := v.Save(); err != nil {
			return nil, fmt.Errorf("create vault: %w", err)
		}
		return v, nil
	}
	if err != nil {
		return nil, err
	}
	entries, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &Vault{Path: path, Entries: entries}, nil
}

// Parse decodes and validates vault YAML. Unknown fields are rejected so
// typos made while hand-editing are caught.
func Parse(data []byte) ([]Entry, error) {
	var doc document
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&doc); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	for i := range doc.Entries {
		doc.Entries[i] = normalize(doc.Entries[i])
	}
	if err := validate(doc.Entries); err != nil {
		return nil, err
	}
	sortEntries(doc.Entries)
	return doc.Entries, nil
}

// ParseEntry decodes a single entry (used when editing one entry in $EDITOR).
func ParseEntry(data []byte) (Entry, error) {
	var e Entry
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&e); err != nil {
		if errors.Is(err, io.EOF) {
			return e, errors.New("empty entry")
		}
		return e, err
	}
	e = normalize(e)
	if e.Name == "" {
		return e, errors.New("name is required")
	}
	return e, nil
}

// MarshalEntry encodes a single entry for editing.
func MarshalEntry(e Entry) ([]byte, error) {
	// Always emit secret so the user can see and flip it.
	type full struct {
		Name   string `yaml:"name"`
		Value  string `yaml:"value"`
		Group  string `yaml:"group"`
		Secret bool   `yaml:"secret"`
	}
	return yaml.Marshal(full(e))
}

// Marshal encodes entries as vault YAML.
func Marshal(entries []Entry) ([]byte, error) {
	if entries == nil {
		entries = []Entry{}
	}
	return yaml.Marshal(document{Entries: entries})
}

// normalize trims names/groups and drops trailing newlines from values, so a
// pasted value never ends with an Enter that would run the command.
func normalize(e Entry) Entry {
	e.Name = strings.TrimSpace(e.Name)
	e.Group = strings.TrimSpace(e.Group)
	e.Value = strings.TrimRight(e.Value, "\r\n")
	return e
}

func validate(entries []Entry) error {
	seen := make(map[string]bool, len(entries))
	for i, e := range entries {
		if e.Name == "" {
			return fmt.Errorf("entry %d: name is required", i+1)
		}
		k := strings.ToLower(e.Name)
		if seen[k] {
			return fmt.Errorf("duplicate name %q (names are unique, ignoring case)", e.Name)
		}
		seen[k] = true
	}
	return nil
}

func sortEntries(entries []Entry) {
	sort.SliceStable(entries, func(i, j int) bool {
		gi, gj := strings.ToLower(entries[i].Group), strings.ToLower(entries[j].Group)
		if gi != gj {
			return gi < gj
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
}

// Index returns the position of the entry named name (case-insensitive), or -1.
func (v *Vault) Index(name string) int {
	for i, e := range v.Entries {
		if strings.EqualFold(e.Name, name) {
			return i
		}
	}
	return -1
}

// Get returns the entry named name (case-insensitive).
func (v *Vault) Get(name string) (Entry, error) {
	if i := v.Index(name); i >= 0 {
		return v.Entries[i], nil
	}
	return Entry{}, fmt.Errorf("%w: %s", ErrNotFound, name)
}

// Add inserts a new entry and saves the vault.
func (v *Vault) Add(e Entry) error {
	return v.Update("", e)
}

// Update replaces the entry named oldName (or adds e when oldName is "") and
// saves the vault. The in-memory vault is unchanged if validation fails.
func (v *Vault) Update(oldName string, e Entry) error {
	e = normalize(e)
	next := make([]Entry, 0, len(v.Entries)+1)
	replaced := false
	for _, cur := range v.Entries {
		if oldName != "" && strings.EqualFold(cur.Name, oldName) {
			next = append(next, e)
			replaced = true
			continue
		}
		next = append(next, cur)
	}
	if oldName != "" && !replaced {
		return fmt.Errorf("%w: %s", ErrNotFound, oldName)
	}
	if oldName == "" {
		next = append(next, e)
	}
	return v.replace(next)
}

// Delete removes the entry named name and saves the vault.
func (v *Vault) Delete(name string) error {
	i := v.Index(name)
	if i < 0 {
		return fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	next := append(append([]Entry{}, v.Entries[:i]...), v.Entries[i+1:]...)
	return v.replace(next)
}

// ReplaceAll validates and saves a whole new set of entries.
func (v *Vault) ReplaceAll(entries []Entry) error {
	for i := range entries {
		entries[i] = normalize(entries[i])
	}
	return v.replace(entries)
}

func (v *Vault) replace(next []Entry) error {
	if err := validate(next); err != nil {
		return err
	}
	sortEntries(next)
	old := v.Entries
	v.Entries = next
	if err := v.Save(); err != nil {
		v.Entries = old
		return err
	}
	return nil
}

// WriteRaw validates hand-edited YAML and, if valid, saves it byte-for-byte
// (keeping the user's comments and layout) with the usual backup.
func (v *Vault) WriteRaw(data []byte) error {
	entries, err := Parse(data)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(v.Path), 0o700); err != nil {
		return err
	}
	if old, err := os.ReadFile(v.Path); err == nil {
		if err := writeAtomic(v.Path+".bak", old); err != nil {
			return fmt.Errorf("write backup: %w", err)
		}
	}
	if err := writeAtomic(v.Path, data); err != nil {
		return err
	}
	v.Entries = entries
	return nil
}

// Save writes the vault atomically (temp file + rename), keeping the previous
// file as <path>.bak. Files are created with mode 0600.
func (v *Vault) Save() error {
	data, err := Marshal(v.Entries)
	if err != nil {
		return err
	}
	dir := filepath.Dir(v.Path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if old, err := os.ReadFile(v.Path); err == nil {
		if err := writeAtomic(v.Path+".bak", old); err != nil {
			return fmt.Errorf("write backup: %w", err)
		}
	}
	return writeAtomic(v.Path, data)
}

func writeAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op after a successful rename
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
