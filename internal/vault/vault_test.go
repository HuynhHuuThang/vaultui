package vault

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func tempPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "sub", "vault.yaml")
}

func TestOpenCreatesEmptyVaultWith0600(t *testing.T) {
	p := tempPath(t)
	v, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Entries) != 0 {
		t.Fatalf("want empty vault, got %d entries", len(v.Entries))
	}
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("want 0600, got %o", st.Mode().Perm())
	}
}

func TestRoundTripMultilineAndSort(t *testing.T) {
	p := tempPath(t)
	v, _ := Open(p)
	must(t, v.Add(Entry{Name: "zeta", Value: "z"}))
	must(t, v.Add(Entry{Name: "cert", Value: "line1\nline2", Group: "prod", Secret: true}))
	must(t, v.Add(Entry{Name: "alpha", Value: "a", Group: "prod"}))

	data, _ := os.ReadFile(p)
	if !strings.Contains(string(data), "value: |-") {
		t.Fatalf("multi-line value should use a literal block:\n%s", data)
	}

	v2, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, e := range v2.Entries {
		got = append(got, e.Group+"/"+e.Name)
	}
	want := "/zeta prod/alpha prod/cert"
	if strings.Join(got, " ") != want {
		t.Fatalf("order: got %v want %s", got, want)
	}
	c, err := v2.Get("CERT")
	if err != nil || c.Value != "line1\nline2" || !c.Secret {
		t.Fatalf("bad entry %+v %v", c, err)
	}
}

func TestDuplicateNamesRejectedIgnoringCase(t *testing.T) {
	v, _ := Open(tempPath(t))
	must(t, v.Add(Entry{Name: "db-pw", Value: "x"}))
	if err := v.Add(Entry{Name: "DB-PW", Value: "y"}); err == nil {
		t.Fatal("expected duplicate error")
	}
	if len(v.Entries) != 1 {
		t.Fatal("failed add must not change the vault")
	}
	if _, err := Parse([]byte("entries:\n- name: a\n- name: A\n")); err == nil {
		t.Fatal("Parse should reject duplicates")
	}
}

func TestUpdateRenameAndDelete(t *testing.T) {
	v, _ := Open(tempPath(t))
	must(t, v.Add(Entry{Name: "a", Value: "1"}))
	must(t, v.Add(Entry{Name: "b", Value: "2"}))
	must(t, v.Update("a", Entry{Name: "a2", Value: "11"}))
	if _, err := v.Get("a"); !errors.Is(err, ErrNotFound) {
		t.Fatal("old name should be gone")
	}
	if err := v.Update("b", Entry{Name: "A2"}); err == nil {
		t.Fatal("rename onto existing name should fail")
	}
	must(t, v.Delete("b"))
	if len(v.Entries) != 1 || v.Entries[0].Name != "a2" {
		t.Fatalf("unexpected entries %+v", v.Entries)
	}
}

func TestSaveKeepsBackup(t *testing.T) {
	p := tempPath(t)
	v, _ := Open(p)
	must(t, v.Add(Entry{Name: "first", Value: "1"}))
	must(t, v.Add(Entry{Name: "second", Value: "2"}))
	bak, err := os.ReadFile(p + ".bak")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(bak), "first") || strings.Contains(string(bak), "second") {
		t.Fatalf("backup should hold the previous version:\n%s", bak)
	}
}

func TestParseRejectsUnknownFieldsAndMissingName(t *testing.T) {
	if _, err := Parse([]byte("entries:\n- name: a\n  valeu: typo\n")); err == nil {
		t.Fatal("unknown field should be rejected")
	}
	if _, err := Parse([]byte("entries:\n- value: x\n")); err == nil {
		t.Fatal("missing name should be rejected")
	}
	if e, err := Parse([]byte("")); err != nil || len(e) != 0 {
		t.Fatal("empty file should be an empty vault")
	}
}

func TestTrailingNewlineStripped(t *testing.T) {
	es, err := Parse([]byte("entries:\n- name: k\n  value: |\n    kubectl get pods\n"))
	must(t, err)
	if es[0].Value != "kubectl get pods" {
		t.Fatalf("got %q", es[0].Value)
	}
}

func TestEntryRoundTrip(t *testing.T) {
	in := Entry{Name: "x", Value: "a\nb", Group: "g", Secret: true}
	data, err := MarshalEntry(in)
	must(t, err)
	out, err := ParseEntry(data)
	must(t, err)
	if out != in {
		t.Fatalf("got %+v want %+v", out, in)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
