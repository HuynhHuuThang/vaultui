// Package tui is the interactive vaultui table.
package tui

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/mattn/go-runewidth"

	"vaultui/internal/vault"
)

type mode int

const (
	modeList mode = iota
	modeFilter
	modeForm
	modeConfirmDelete
	modeHelp
)

const mask = "****"

// Deps are the side effects the model needs, injectable for tests.
type Deps struct {
	Copy      func(string) error
	EditorCmd func(path string) *exec.Cmd
}

// Model is the Bubble Tea model.
type Model struct {
	v    *vault.Vault
	deps Deps

	mode          mode
	visible       []int // indices into v.Entries matching the filter
	cursor        int   // index into visible
	offset        int   // first visible row
	width, height int

	filter   textinput.Model
	revealed map[string]bool // lower-cased names of secrets currently shown
	pending  string          // first key of a two-key chord: "g" or "d"

	status    string
	statusErr bool
	statusSeq int

	form form

	// CopiedOnQuit is the name copied by Enter just before quitting.
	CopiedOnQuit string
}

type form struct {
	oldName string // "" when adding
	inputs  [3]textinput.Model
	secret  bool
	focus   int // 0 name, 1 group, 2 value, 3 secret toggle
	err     string
}

const (
	fName = iota
	fGroup
	fValue
	fSecret
)

type statusClearMsg struct{ seq int }

type editorDoneMsg struct {
	oldName string
	path    string
	orig    []byte
	err     error
}

// New builds a model over an opened vault.
func New(v *vault.Vault, deps Deps) *Model {
	f := textinput.New()
	f.Prompt = "/"
	f.Placeholder = "filter by name or group"
	m := &Model{v: v, deps: deps, filter: f, revealed: map[string]bool{}, width: 80, height: 24}
	m.refilter("")
	return m
}

func (m *Model) Init() tea.Cmd { return nil }

// ---------------------------------------------------------------- update

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.clampScroll()
		return m, nil
	case statusClearMsg:
		if msg.seq == m.statusSeq {
			m.status = ""
		}
		return m, nil
	case editorDoneMsg:
		return m, m.finishEditor(msg)
	case tea.KeyMsg:
		switch m.mode {
		case modeFilter:
			return m, m.updateFilter(msg)
		case modeForm:
			return m, m.updateForm(msg)
		case modeConfirmDelete:
			return m, m.updateConfirm(msg)
		case modeHelp:
			m.mode = modeList
			return m, nil
		default:
			return m, m.updateList(msg)
		}
	}
	return m, nil
}

func (m *Model) updateList(msg tea.KeyMsg) tea.Cmd {
	key := msg.String()
	pending := m.pending
	m.pending = ""

	switch {
	case pending == "g" && key == "g":
		m.moveTo(0)
		return nil
	case pending == "d" && key == "d":
		if _, ok := m.selected(); ok {
			m.mode = modeConfirmDelete
		}
		return nil
	}

	switch key {
	case "ctrl+c", "q":
		return tea.Quit
	case "esc":
		if m.filter.Value() != "" {
			m.filter.SetValue("")
			m.refilter(m.selectedName())
			return nil
		}
		return tea.Quit
	case "j", "down":
		m.moveTo(m.cursor + 1)
	case "k", "up":
		m.moveTo(m.cursor - 1)
	case "G", "end":
		m.moveTo(len(m.visible) - 1)
	case "home":
		m.moveTo(0)
	case "ctrl+d":
		m.moveTo(m.cursor + m.rows()/2)
	case "ctrl+u":
		m.moveTo(m.cursor - m.rows()/2)
	case "g", "d":
		m.pending = key
	case "/":
		m.mode = modeFilter
		return m.filter.Focus()
	case "?":
		m.mode = modeHelp
	case "y", "enter":
		e, ok := m.selected()
		if !ok {
			return nil
		}
		if err := m.deps.Copy(e.Value); err != nil {
			return m.setStatus("copy failed: "+err.Error(), true)
		}
		if key == "enter" {
			m.CopiedOnQuit = e.Name
			return tea.Quit
		}
		return m.setStatus("Copied: "+e.Name, false)
	case "Y":
		e, ok := m.selected()
		if !ok {
			return nil
		}
		if err := m.deps.Copy(e.Name); err != nil {
			return m.setStatus("copy failed: "+err.Error(), true)
		}
		return m.setStatus("Copied name: "+e.Name, false)
	case "v":
		if e, ok := m.selected(); ok && e.Secret {
			k := strings.ToLower(e.Name)
			m.revealed[k] = !m.revealed[k]
		}
	case "a":
		m.openForm(vault.Entry{}, "")
		return m.form.inputs[fName].Focus()
	case "e":
		e, ok := m.selected()
		if !ok {
			return nil
		}
		if e.Multiline() { // a one-line input would flatten it
			return m.openEditor(e)
		}
		m.openForm(e, e.Name)
		return m.form.inputs[fName].Focus()
	case "E":
		if e, ok := m.selected(); ok {
			return m.openEditor(e)
		}
	}
	return nil
}

func (m *Model) updateFilter(msg tea.KeyMsg) tea.Cmd {
	switch msg.String() {
	case "ctrl+c":
		return tea.Quit
	case "esc":
		m.filter.SetValue("")
		m.filter.Blur()
		m.mode = modeList
		m.refilter(m.selectedName())
		return nil
	case "enter":
		m.filter.Blur()
		m.mode = modeList
		return nil
	case "down", "ctrl+j", "ctrl+n":
		m.moveTo(m.cursor + 1)
		return nil
	case "up", "ctrl+k", "ctrl+p":
		m.moveTo(m.cursor - 1)
		return nil
	}
	var cmd tea.Cmd
	m.filter, cmd = m.filter.Update(msg)
	m.refilter("")
	return cmd
}

func (m *Model) updateConfirm(msg tea.KeyMsg) tea.Cmd {
	m.mode = modeList
	if msg.String() != "y" {
		return m.setStatus("Delete cancelled", false)
	}
	e, ok := m.selected()
	if !ok {
		return nil
	}
	if err := m.v.Delete(e.Name); err != nil {
		return m.setStatus(err.Error(), true)
	}
	delete(m.revealed, strings.ToLower(e.Name))
	cur := m.cursor
	m.refilter("")
	m.moveTo(cur)
	return m.setStatus("Deleted: "+e.Name, false)
}

// ---------------------------------------------------------------- form

func (m *Model) openForm(e vault.Entry, oldName string) {
	var f form
	f.oldName = oldName
	f.secret = e.Secret
	placeholders := [3]string{"e.g. aks-prod", "optional, e.g. prod", "value (may be empty)"}
	values := [3]string{e.Name, e.Group, e.Value}
	for i := range f.inputs {
		in := textinput.New()
		in.Prompt = ""
		in.Placeholder = placeholders[i]
		in.SetValue(values[i])
		f.inputs[i] = in
	}
	f.inputs[fValue].EchoCharacter = '*'
	m.form = f
	m.applySecretEcho()
	m.mode = modeForm
}

func (m *Model) applySecretEcho() {
	if m.form.secret {
		m.form.inputs[fValue].EchoMode = textinput.EchoPassword
	} else {
		m.form.inputs[fValue].EchoMode = textinput.EchoNormal
	}
}

func (m *Model) focusForm(i int) tea.Cmd {
	m.form.focus = (i + 4) % 4
	var cmd tea.Cmd
	for j := range m.form.inputs {
		if j == m.form.focus {
			cmd = m.form.inputs[j].Focus()
		} else {
			m.form.inputs[j].Blur()
		}
	}
	return cmd
}

func (m *Model) updateForm(msg tea.KeyMsg) tea.Cmd {
	switch msg.String() {
	case "esc", "ctrl+c":
		m.mode = modeList
		return nil
	case "tab", "down":
		return m.focusForm(m.form.focus + 1)
	case "shift+tab", "up":
		return m.focusForm(m.form.focus - 1)
	case "ctrl+s":
		m.form.secret = !m.form.secret
		m.applySecretEcho()
		return nil
	case " ":
		if m.form.focus == fSecret {
			m.form.secret = !m.form.secret
			m.applySecretEcho()
			return nil
		}
	case "enter":
		return m.submitForm()
	}
	if m.form.focus == fSecret {
		return nil
	}
	var cmd tea.Cmd
	m.form.inputs[m.form.focus], cmd = m.form.inputs[m.form.focus].Update(msg)
	m.form.err = ""
	return cmd
}

func (m *Model) submitForm() tea.Cmd {
	e := vault.Entry{
		Name:   m.form.inputs[fName].Value(),
		Group:  m.form.inputs[fGroup].Value(),
		Value:  m.form.inputs[fValue].Value(),
		Secret: m.form.secret,
	}
	if strings.TrimSpace(e.Name) == "" {
		m.form.err = "name is required"
		return nil
	}
	var err error
	if m.form.oldName == "" {
		err = m.v.Add(e)
	} else {
		err = m.v.Update(m.form.oldName, e)
	}
	if err != nil {
		m.form.err = err.Error()
		return nil
	}
	m.mode = modeList
	m.refilter(strings.TrimSpace(e.Name))
	return m.setStatus("Saved: "+strings.TrimSpace(e.Name), false)
}

// ---------------------------------------------------------------- editor

func (m *Model) openEditor(e vault.Entry) tea.Cmd {
	data, err := vault.MarshalEntry(e)
	if err != nil {
		return m.setStatus(err.Error(), true)
	}
	f, err := os.CreateTemp("", "vaultui-entry-*.yaml")
	if err != nil {
		return m.setStatus(err.Error(), true)
	}
	_ = f.Chmod(0o600)
	_, werr := f.Write(data)
	cerr := f.Close()
	if werr != nil || cerr != nil {
		os.Remove(f.Name())
		return m.setStatus("cannot write temp file", true)
	}
	path := f.Name()
	return tea.ExecProcess(m.deps.EditorCmd(path), func(err error) tea.Msg {
		return editorDoneMsg{oldName: e.Name, path: path, orig: data, err: err}
	})
}

func (m *Model) finishEditor(msg editorDoneMsg) tea.Cmd {
	data, rerr := os.ReadFile(msg.path)
	os.Remove(msg.path)
	if msg.err != nil {
		return m.setStatus("editor: "+msg.err.Error(), true)
	}
	if rerr != nil {
		return m.setStatus(rerr.Error(), true)
	}
	if string(data) == string(msg.orig) {
		return m.setStatus("No changes", false)
	}
	e, err := vault.ParseEntry(data)
	if err != nil {
		return m.setStatus("Edit discarded: "+err.Error(), true)
	}
	if err := m.v.Update(msg.oldName, e); err != nil {
		return m.setStatus("Edit discarded: "+err.Error(), true)
	}
	m.refilter(e.Name)
	return m.setStatus("Saved: "+e.Name, false)
}

// ---------------------------------------------------------------- helpers

func (m *Model) setStatus(s string, isErr bool) tea.Cmd {
	m.status, m.statusErr = s, isErr
	m.statusSeq++
	seq := m.statusSeq
	d := 2 * time.Second
	if isErr {
		d = 5 * time.Second
	}
	return tea.Tick(d, func(time.Time) tea.Msg { return statusClearMsg{seq} })
}

func (m *Model) selected() (vault.Entry, bool) {
	if m.cursor < 0 || m.cursor >= len(m.visible) {
		return vault.Entry{}, false
	}
	return m.v.Entries[m.visible[m.cursor]], true
}

func (m *Model) selectedName() string {
	e, _ := m.selected()
	return e.Name
}

// refilter recomputes visible rows and, if keep is non-empty, puts the cursor
// on that entry.
func (m *Model) refilter(keep string) {
	q := strings.ToLower(strings.TrimSpace(m.filter.Value()))
	m.visible = m.visible[:0]
	for i, e := range m.v.Entries {
		if q == "" || subsequence(strings.ToLower(e.Group+" "+e.Name), q) {
			m.visible = append(m.visible, i)
		}
	}
	m.cursor = 0
	if keep != "" {
		for vi, i := range m.visible {
			if strings.EqualFold(m.v.Entries[i].Name, keep) {
				m.cursor = vi
			}
		}
	}
	m.clampScroll()
}

func subsequence(s, q string) bool {
	rs := []rune(s)
	i := 0
	for _, c := range q {
		if c == ' ' {
			continue
		}
		for i < len(rs) && rs[i] != c {
			i++
		}
		if i == len(rs) {
			return false
		}
		i++
	}
	return true
}

func (m *Model) moveTo(i int) {
	if i >= len(m.visible) {
		i = len(m.visible) - 1
	}
	if i < 0 {
		i = 0
	}
	m.cursor = i
	m.clampScroll()
}

func (m *Model) rows() int {
	r := m.height - 4 // title, column header, blank, footer
	if r < 1 {
		r = 1
	}
	return r
}

func (m *Model) clampScroll() {
	r := m.rows()
	if m.cursor < m.offset {
		m.offset = m.cursor
	}
	if m.cursor >= m.offset+r {
		m.offset = m.cursor - r + 1
	}
	if max := len(m.visible) - r; m.offset > max {
		m.offset = max
	}
	if m.offset < 0 {
		m.offset = 0
	}
}

// ---------------------------------------------------------------- view

var (
	titleStyle  = lipgloss.NewStyle().Bold(true)
	headerStyle = lipgloss.NewStyle().Bold(true).Underline(true)
	dimStyle    = lipgloss.NewStyle().Faint(true)
	selStyle    = lipgloss.NewStyle().Reverse(true)
	okStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	errStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
)

func (m *Model) View() string {
	switch m.mode {
	case modeForm:
		return m.viewForm()
	case modeHelp:
		return helpText
	}
	return m.viewList()
}

func (m *Model) displayValue(e vault.Entry) string {
	if e.Secret && !m.revealed[strings.ToLower(e.Name)] {
		return mask
	}
	if first, _, multi := strings.Cut(e.Value, "\n"); multi {
		return first + " ↵"
	}
	return e.Value
}

func tag(e vault.Entry) string {
	if e.Group == "" {
		return ""
	}
	return e.Group + " · "
}

func (m *Model) viewList() string {
	var b strings.Builder
	w := m.width

	title := titleStyle.Render("vaultui") + dimStyle.Render(fmt.Sprintf("  %d entries", len(m.v.Entries)))
	if m.mode == modeFilter || m.filter.Value() != "" {
		title += "   " + m.filter.View()
	}
	b.WriteString(title + "\n")

	nameW := 4
	for _, i := range m.visible {
		e := m.v.Entries[i]
		if n := runewidth.StringWidth(tag(e) + e.Name); n > nameW {
			nameW = n
		}
	}
	if lim := w * 45 / 100; nameW > lim {
		nameW = lim
	}
	if nameW < 4 {
		nameW = 4
	}
	valW := w - nameW - 4 // "  " marker + "  " gap
	if valW < 4 {
		valW = 4
	}

	b.WriteString("  " + headerStyle.Render(runewidth.FillRight("NAME", nameW)) + "  " + headerStyle.Render("VALUE") + "\n")

	if len(m.v.Entries) == 0 {
		b.WriteString(dimStyle.Render("  No entries yet. Press a to add one, ? for help.") + "\n")
	} else if len(m.visible) == 0 {
		b.WriteString(dimStyle.Render("  No matches.") + "\n")
	}

	end := m.offset + m.rows()
	if end > len(m.visible) {
		end = len(m.visible)
	}
	for vi := m.offset; vi < end; vi++ {
		e := m.v.Entries[m.visible[vi]]
		t := tag(e)
		name := runewidth.Truncate(t+e.Name, nameW, "…")
		val := runewidth.Truncate(m.displayValue(e), valW, "…")
		if vi == m.cursor {
			line := "> " + runewidth.FillRight(name, nameW) + "  " + runewidth.FillRight(val, valW)
			b.WriteString(selStyle.Render(line) + "\n")
			continue
		}
		var nameCell string
		if t != "" && strings.HasPrefix(name, t) {
			nameCell = dimStyle.Render(t) + name[len(t):]
		} else if t != "" {
			nameCell = dimStyle.Render(name)
		} else {
			nameCell = name
		}
		pad := strings.Repeat(" ", max(0, nameW-runewidth.StringWidth(name)))
		b.WriteString("  " + nameCell + pad + "  " + val + "\n")
	}

	// pad so the footer stays at the bottom
	shown := end - m.offset
	if len(m.visible) == 0 {
		shown = 1
	}
	for i := shown; i < m.rows(); i++ {
		b.WriteString("\n")
	}
	b.WriteString(m.footer())
	return b.String()
}

func (m *Model) footer() string {
	switch {
	case m.mode == modeConfirmDelete:
		return errStyle.Render(fmt.Sprintf("Delete %q? y/N", m.selectedName()))
	case m.mode == modeFilter:
		return dimStyle.Render("type to filter · enter keep · esc clear")
	case m.status != "" && m.statusErr:
		return errStyle.Render(m.status)
	case m.status != "":
		return okStyle.Render("✓ " + m.status)
	}
	return dimStyle.Render("j/k move · y copy · ⏎ copy+quit · / filter · a add · e edit · dd delete · ? help · q quit")
}

func (m *Model) viewForm() string {
	f := m.form
	var b strings.Builder
	title := "Add entry"
	if f.oldName != "" {
		title = "Edit entry: " + f.oldName
	}
	b.WriteString(titleStyle.Render(title) + "\n\n")
	labels := [3]string{"Name", "Group", "Value"}
	for i, l := range labels {
		marker := "  "
		if f.focus == i {
			marker = "> "
		}
		b.WriteString(marker + runewidth.FillRight(l, 8) + f.inputs[i].View() + "\n")
	}
	box := "[ ]"
	if f.secret {
		box = "[x]"
	}
	marker := "  "
	if f.focus == fSecret {
		marker = "> "
	}
	b.WriteString(marker + runewidth.FillRight("Secret", 8) + box + dimStyle.Render("  (shown as **** in the list)") + "\n\n")
	b.WriteString(dimStyle.Render("tab/↑↓ move · space or ctrl+s toggle secret · enter save · esc cancel") + "\n")
	if f.err != "" {
		b.WriteString(errStyle.Render(f.err) + "\n")
	}
	return b.String()
}

const helpText = `vaultui keys

  j / k, ↓ / ↑     move down / up
  gg / G           go to top / bottom
  ctrl+d / ctrl+u  half page down / up
  /                filter by name or group (enter keep, esc clear)

  y                copy value, stay open
  enter            copy value and quit
  Y                copy key name
  v                show / hide a secret

  a                add entry
  e                edit entry in a form (multi-line values open $EDITOR)
  E                edit entry in $EDITOR
  dd               delete entry (asks to confirm)

  ?                this help
  q / esc          quit (esc clears the filter first)

press any key to go back`
