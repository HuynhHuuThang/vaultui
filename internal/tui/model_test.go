package tui

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"vaultui/internal/vault"
)

type harness struct {
	m      *Model
	copied []string
}

func newHarness(t *testing.T, entries ...vault.Entry) *harness {
	t.Helper()
	v, err := vault.Open(filepath.Join(t.TempDir(), "vault.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if err := v.Add(e); err != nil {
			t.Fatal(err)
		}
	}
	h := &harness{}
	h.m = New(v, Deps{
		Copy:      func(s string) error { h.copied = append(h.copied, s); return nil },
		EditorCmd: func(string) *exec.Cmd { return exec.Command("true") },
	})
	h.m.Update(tea.WindowSizeMsg{Width: 100, Height: 20})
	return h
}

func (h *harness) keys(ks ...string) tea.Cmd {
	var cmd tea.Cmd
	for _, k := range ks {
		var msg tea.KeyMsg
		switch k {
		case "enter":
			msg = tea.KeyMsg{Type: tea.KeyEnter}
		case "esc":
			msg = tea.KeyMsg{Type: tea.KeyEsc}
		case "tab":
			msg = tea.KeyMsg{Type: tea.KeyTab}
		case "ctrl+s":
			msg = tea.KeyMsg{Type: tea.KeyCtrlS}
		case "ctrl+d":
			msg = tea.KeyMsg{Type: tea.KeyCtrlD}
		default:
			msg = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
		}
		_, cmd = h.m.Update(msg)
	}
	return cmd
}

func (h *harness) typeText(s string) {
	for _, r := range s {
		h.m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
}

func isQuit(cmd tea.Cmd) bool {
	if cmd == nil {
		return false
	}
	_, ok := cmd().(tea.QuitMsg)
	return ok
}

var sample = []vault.Entry{
	{Name: "aks-prod", Value: "aks-westeu-prod-01", Group: "prod"},
	{Name: "db-pw", Value: "hunter2", Group: "prod", Secret: true},
	{Name: "empty", Value: ""},
	{Name: "rg", Value: "rg-shared"},
}

// Sorted order: empty, rg, prod·aks-prod, prod·db-pw

func TestNavigateAndYank(t *testing.T) {
	h := newHarness(t, sample...)
	h.keys("j", "j", "y")
	if got := h.copied; len(got) != 1 || got[0] != "aks-westeu-prod-01" {
		t.Fatalf("copied %v", got)
	}
	h.keys("G", "y")
	if h.copied[1] != "hunter2" {
		t.Fatalf("G then y should copy the secret value, got %q", h.copied[1])
	}
	h.keys("g", "g", "Y")
	if h.copied[2] != "empty" {
		t.Fatalf("gg then Y should copy first name, got %q", h.copied[2])
	}
	h.keys("k") // stays at top
	if h.m.cursor != 0 {
		t.Fatal("k at top should not move")
	}
	if !strings.Contains(h.m.View(), "Copied name: empty") {
		t.Fatal("status should confirm the copy")
	}
}

func TestEnterCopiesAndQuits(t *testing.T) {
	h := newHarness(t, sample...)
	cmd := h.keys("j", "enter")
	if !isQuit(cmd) || h.copied[0] != "rg-shared" || h.m.CopiedOnQuit != "rg" {
		t.Fatalf("enter should copy and quit; copied=%v", h.copied)
	}
}

func TestSecretMaskedAndReveal(t *testing.T) {
	h := newHarness(t, sample...)
	if strings.Contains(h.m.View(), "hunter2") || !strings.Contains(h.m.View(), "****") {
		t.Fatal("secret must be masked")
	}
	h.keys("G", "v")
	if !strings.Contains(h.m.View(), "hunter2") {
		t.Fatal("v should reveal the secret")
	}
	h.keys("v")
	if strings.Contains(h.m.View(), "hunter2") {
		t.Fatal("v again should hide it")
	}
	if !strings.Contains(h.m.View(), "aks-westeu-prod-01") {
		t.Fatal("plain values are shown in full")
	}
}

func TestFilter(t *testing.T) {
	h := newHarness(t, sample...)
	h.keys("/")
	h.typeText("prod")
	if len(h.m.visible) != 2 {
		t.Fatalf("filter 'prod' should match the 2 prod entries, got %d", len(h.m.visible))
	}
	h.keys("enter", "j", "y")
	if h.copied[0] != "hunter2" {
		t.Fatalf("got %v", h.copied)
	}
	h.keys("esc")
	if len(h.m.visible) != 4 {
		t.Fatal("esc should clear the filter")
	}
	if isQuit(h.keys("esc")) == false {
		t.Fatal("esc with no filter should quit")
	}
}

func TestDeleteNeedsConfirm(t *testing.T) {
	h := newHarness(t, sample...)
	h.keys("d", "d", "n")
	if len(h.m.v.Entries) != 4 {
		t.Fatal("n should cancel delete")
	}
	h.keys("d", "d", "y")
	if len(h.m.v.Entries) != 3 {
		t.Fatal("y should delete")
	}
	if _, err := h.m.v.Get("empty"); err == nil {
		t.Fatal("wrong entry deleted")
	}
}

func TestAddSecretViaForm(t *testing.T) {
	h := newHarness(t)
	if !strings.Contains(h.m.View(), "press a to add") && !strings.Contains(h.m.View(), "Press a to add") {
		t.Fatal("empty state hint missing")
	}
	h.keys("a")
	h.typeText("token")
	h.keys("tab")
	h.typeText("stg")
	h.keys("tab")
	h.typeText("s3cr3t")
	if strings.Contains(h.m.View(), "s3cr3t") == false {
		t.Fatal("value visible while not secret")
	}
	h.keys("ctrl+s")
	if strings.Contains(h.m.View(), "s3cr3t") {
		t.Fatal("value must be hidden once marked secret")
	}
	h.keys("enter")
	e, err := h.m.v.Get("token")
	if err != nil || e.Value != "s3cr3t" || e.Group != "stg" || !e.Secret {
		t.Fatalf("got %+v %v", e, err)
	}
}

func TestFormRejectsDuplicate(t *testing.T) {
	h := newHarness(t, sample...)
	h.keys("a")
	h.typeText("RG")
	h.keys("enter")
	if h.m.mode != modeForm || !strings.Contains(h.m.View(), "duplicate") {
		t.Fatal("duplicate name should keep the form open with an error")
	}
}

func TestEditRenames(t *testing.T) {
	h := newHarness(t, sample...)
	h.keys("j", "e") // rg
	h.typeText("-new")
	h.keys("enter")
	if _, err := h.m.v.Get("rg-new"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.m.v.Get("rg"); err == nil {
		t.Fatal("old name should be gone")
	}
}

func TestMultilineDisplay(t *testing.T) {
	h := newHarness(t, vault.Entry{Name: "cert", Value: "-----BEGIN-----\nabc"})
	if !strings.Contains(h.m.View(), "-----BEGIN----- ↵") {
		t.Fatal("multi-line values show first line + ↵")
	}
}
