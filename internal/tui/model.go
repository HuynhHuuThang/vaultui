// Package tui is the interactive vaultui table.
package tui

import (
	"fmt"
	"hash/fnv"
	"os"
	"os/exec"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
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
	Paste     func() (string, error)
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

	// in-session undo/redo: snapshots of the entries before each change
	undoStack, redoStack [][]vault.Entry

	// CopiedOnQuit is the name copied by Enter just before quitting.
	CopiedOnQuit string
}

// form is a small modal editor: NORMAL mode moves between fields, INSERT mode
// edits the focused field, ":" opens a command line (:w, :q, :q!).
type form struct {
	oldName string // "" when adding
	orig    vault.Entry
	inputs  [3]textinput.Model
	secret  bool
	focus   int
	insert  bool
	pending string // "g" or "c"

	cmdActive bool
	cmdBuf    string

	sugIdx int // highlighted group suggestion

	msg    string
	msgErr bool
}

// Form fields, in the same order as the table columns.
const (
	fGroup = iota
	fName
	fValue
	fSecret
	numFields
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
	f.Placeholder = "filter by group or name"
	m := &Model{v: v, deps: deps, filter: f, revealed: map[string]bool{}, width: 80, height: 24}
	m.refilter("")
	return m
}

func (m *Model) Init() tea.Cmd { return nil }

// ================================================================ update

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
	case "e":
		e, ok := m.selected()
		if !ok {
			return nil
		}
		if e.Multiline() { // a one-line input would flatten it
			return m.openEditor(e)
		}
		m.openForm(e, e.Name)
	case "E":
		if e, ok := m.selected(); ok {
			return m.openEditor(e)
		}
	case "p":
		return m.pasteIntoSelected()
	case "u":
		return m.undo()
	case "ctrl+r":
		return m.redo()
	}
	return nil
}

// pasteIntoSelected replaces the selected entry's value with the clipboard.
func (m *Model) pasteIntoSelected() tea.Cmd {
	e, ok := m.selected()
	if !ok {
		return nil
	}
	s, err := m.readClipboard()
	if err != nil {
		return m.setStatus(err.Error(), true)
	}
	if s == e.Value {
		return m.setStatus("Value is already the same as the clipboard", false)
	}
	next := e
	next.Value = s
	if err := m.mutate(func() error { return m.v.Update(e.Name, next) }); err != nil {
		return m.setStatus(err.Error(), true)
	}
	m.refilter(e.Name)
	return m.setStatus("Pasted into "+e.Name+"  (u to undo)", false)
}

func (m *Model) readClipboard() (string, error) {
	if m.deps.Paste == nil {
		return "", fmt.Errorf("paste is not available")
	}
	s, err := m.deps.Paste()
	if err != nil {
		return "", fmt.Errorf("paste failed: %w", err)
	}
	s = strings.TrimRight(s, "\r\n")
	if s == "" {
		return "", fmt.Errorf("Clipboard is empty")
	}
	return s, nil
}

// mutate runs a change to the vault and records an undo snapshot if it worked.
func (m *Model) mutate(fn func() error) error {
	snap := slices.Clone(m.v.Entries)
	if err := fn(); err != nil {
		return err
	}
	m.undoStack = append(m.undoStack, snap)
	if len(m.undoStack) > 100 {
		m.undoStack = m.undoStack[1:]
	}
	m.redoStack = nil
	return nil
}

func (m *Model) undo() tea.Cmd {
	if len(m.undoStack) == 0 {
		return m.setStatus("Already at oldest change", true)
	}
	prev := m.undoStack[len(m.undoStack)-1]
	if err := m.restore(prev); err != nil {
		return m.setStatus(err.Error(), true)
	}
	m.undoStack = m.undoStack[:len(m.undoStack)-1]
	return m.setStatus("Undone  (ctrl+r to redo)", false)
}

func (m *Model) redo() tea.Cmd {
	if len(m.redoStack) == 0 {
		return m.setStatus("Already at newest change", true)
	}
	next := m.redoStack[len(m.redoStack)-1]
	cur := slices.Clone(m.v.Entries)
	keep := m.selectedName()
	if err := m.v.ReplaceAll(slices.Clone(next)); err != nil {
		return m.setStatus(err.Error(), true)
	}
	m.redoStack = m.redoStack[:len(m.redoStack)-1]
	m.undoStack = append(m.undoStack, cur)
	m.refilter(keep)
	return m.setStatus("Redone", false)
}

// restore puts back an undo snapshot and makes the current state redoable.
func (m *Model) restore(snap []vault.Entry) error {
	cur := slices.Clone(m.v.Entries)
	keep := m.selectedName()
	if err := m.v.ReplaceAll(slices.Clone(snap)); err != nil {
		return err
	}
	m.redoStack = append(m.redoStack, cur)
	m.refilter(keep)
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
	if err := m.mutate(func() error { return m.v.Delete(e.Name) }); err != nil {
		return m.setStatus(err.Error(), true)
	}
	delete(m.revealed, strings.ToLower(e.Name))
	cur := m.cursor
	m.refilter("")
	m.moveTo(cur)
	return m.setStatus("Deleted: "+e.Name, false)
}

// ================================================================ form

func (m *Model) openForm(e vault.Entry, oldName string) {
	f := form{oldName: oldName, orig: e, secret: e.Secret}
	placeholders := [3]string{"optional, e.g. prod", "e.g. aks-prod", "value (may be empty)"}
	values := [3]string{e.Group, e.Name, e.Value}
	for i := range f.inputs {
		in := textinput.New()
		in.Prompt = ""
		in.Placeholder = placeholders[i]
		in.SetValue(values[i])
		f.inputs[i] = in
	}
	f.inputs[fValue].EchoCharacter = '*'
	f.focus = fName // start on the one required field, for add and edit alike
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

func (m *Model) formEntry() vault.Entry {
	return vault.Entry{
		Group:  m.form.inputs[fGroup].Value(),
		Name:   m.form.inputs[fName].Value(),
		Value:  m.form.inputs[fValue].Value(),
		Secret: m.form.secret,
	}
}

func (m *Model) formDirty() bool { return m.formEntry() != m.form.orig }

// focusField moves to field i; in INSERT mode the new field gets the cursor.
func (m *Model) focusField(i int) tea.Cmd {
	f := &m.form
	if i < 0 {
		i = 0
	}
	if i >= numFields {
		i = numFields - 1
	}
	f.focus = i
	if i == fSecret {
		f.insert = false
	}
	var cmd tea.Cmd
	for j := range f.inputs {
		if f.insert && j == i {
			cmd = f.inputs[j].Focus()
		} else {
			f.inputs[j].Blur()
		}
	}
	return cmd
}

func (m *Model) startInsert(where string) tea.Cmd {
	f := &m.form
	if f.focus == fSecret {
		f.msg, f.msgErr = "space toggles secret", false
		return nil
	}
	f.insert = true
	f.msg = ""
	in := &f.inputs[f.focus]
	switch where {
	case "start":
		in.CursorStart()
	case "clear":
		in.SetValue("")
	default:
		in.CursorEnd()
	}
	return m.focusField(f.focus)
}

func (m *Model) toggleSecret() {
	m.form.secret = !m.form.secret
	m.applySecretEcho()
}

func (m *Model) updateForm(msg tea.KeyMsg) tea.Cmd {
	f := &m.form
	if f.cmdActive {
		return m.updateFormCmdline(msg)
	}
	if f.insert {
		return m.updateFormInsert(msg)
	}

	key := msg.String()
	pending := f.pending
	f.pending = ""
	switch {
	case pending == "g" && key == "g":
		return m.focusField(0)
	case pending == "c" && key == "c":
		return m.startInsert("clear")
	}

	switch key {
	case "j", "down":
		return m.focusField(f.focus + 1)
	case "k", "up":
		return m.focusField(f.focus - 1)
	case "tab":
		return m.focusField((f.focus + 1) % numFields)
	case "shift+tab":
		return m.focusField((f.focus + numFields - 1) % numFields)
	case "G":
		return m.focusField(numFields - 1)
	case "g", "c":
		f.pending = key
	case "i", "a", "A":
		return m.startInsert("end")
	case "I":
		return m.startInsert("start")
	case "S":
		return m.startInsert("clear")
	case " ", "x":
		if f.focus == fSecret {
			m.toggleSecret()
		}
	case "p":
		return m.pasteIntoField()
	case "enter":
		return m.submitForm()
	case ":":
		f.cmdActive, f.cmdBuf, f.msg = true, "", ""
	case "q":
		m.closeForm(false)
	case "ctrl+c":
		m.closeForm(true)
	}
	return nil
}

func (m *Model) pasteIntoField() tea.Cmd {
	f := &m.form
	if f.focus == fSecret {
		return nil
	}
	s, err := m.readClipboard()
	if err != nil {
		f.msg, f.msgErr = err.Error(), true
		return nil
	}
	if strings.ContainsAny(s, "\r\n") {
		f.msg, f.msgErr = "Clipboard has several lines: use p in the list, or E to edit in $EDITOR", true
		return nil
	}
	in := &f.inputs[f.focus]
	in.SetValue(in.Value() + s)
	in.CursorEnd()
	f.sugIdx, f.msg = 0, ""
	return nil
}

func (m *Model) updateFormInsert(msg tea.KeyMsg) tea.Cmd {
	f := &m.form
	if f.focus == fGroup {
		if sugs := m.shownSuggestions(); len(sugs) > 0 {
			idx := min(f.sugIdx, len(sugs)-1)
			switch msg.String() {
			case "ctrl+n", "down":
				f.sugIdx = (idx + 1) % len(sugs)
				return nil
			case "ctrl+p", "up":
				f.sugIdx = (idx + len(sugs) - 1) % len(sugs)
				return nil
			case "tab", "ctrl+y":
				in := &f.inputs[fGroup]
				if sugs[idx].name != in.Value() {
					in.SetValue(sugs[idx].name)
					in.CursorEnd()
					f.sugIdx = 0
					return nil
				}
			}
		}
	}
	switch msg.String() {
	case "esc", "enter", "ctrl+c", "ctrl+[":
		f.insert = false
		return m.focusField(f.focus)
	case "tab":
		return m.focusField(f.focus + 1)
	case "shift+tab":
		return m.focusField(f.focus - 1)
	}
	before := f.inputs[f.focus].Value()
	var cmd tea.Cmd
	f.inputs[f.focus], cmd = f.inputs[f.focus].Update(msg)
	if f.inputs[f.focus].Value() != before {
		f.sugIdx = 0
	}
	f.msg = ""
	return cmd
}

type groupSug struct {
	name  string
	count int
}

// groups returns the existing groups with their entry counts.
func (m *Model) groups() []groupSug {
	idx := map[string]int{}
	var out []groupSug
	for _, e := range m.v.Entries {
		if e.Group == "" {
			continue
		}
		k := strings.ToLower(e.Group)
		if i, ok := idx[k]; ok {
			out[i].count++
			continue
		}
		idx[k] = len(out)
		out = append(out, groupSug{e.Group, 1})
	}
	return out
}

// canonicalGroup reuses the spelling of an existing group that matches g
// ignoring case, so "PROD" does not create a second "prod" group.
func (m *Model) canonicalGroup(g string) string {
	g = strings.TrimSpace(g)
	for _, s := range m.groups() {
		if strings.EqualFold(s.name, g) {
			return s.name
		}
	}
	return g
}

// groupSuggestions ranks existing groups against what is typed in the Group
// field: prefix matches first, then substring, then fuzzy (subsequence).
func (m *Model) groupSuggestions() []groupSug {
	q := strings.ToLower(strings.TrimSpace(m.form.inputs[fGroup].Value()))
	type ranked struct {
		groupSug
		tier int
	}
	var rs []ranked
	for _, g := range m.groups() {
		n := strings.ToLower(g.name)
		switch {
		case q == "" || strings.HasPrefix(n, q):
			rs = append(rs, ranked{g, 0})
		case strings.Contains(n, q):
			rs = append(rs, ranked{g, 1})
		case subsequence(n, q):
			rs = append(rs, ranked{g, 2})
		}
	}
	sort.SliceStable(rs, func(i, j int) bool {
		if rs[i].tier != rs[j].tier {
			return rs[i].tier < rs[j].tier
		}
		return strings.ToLower(rs[i].name) < strings.ToLower(rs[j].name)
	})
	out := make([]groupSug, 0, 6)
	for _, r := range rs {
		if len(out) == 6 {
			break
		}
		out = append(out, r.groupSug)
	}
	return out
}

// shownSuggestions is the dropdown content: only while typing in the Group
// field, and hidden when the field already holds the only match.
func (m *Model) shownSuggestions() []groupSug {
	f := &m.form
	if m.mode != modeForm || !f.insert || f.focus != fGroup {
		return nil
	}
	sugs := m.groupSuggestions()
	if len(sugs) == 1 && sugs[0].name == f.inputs[fGroup].Value() {
		return nil
	}
	return sugs
}

func (m *Model) updateFormCmdline(msg tea.KeyMsg) tea.Cmd {
	f := &m.form
	switch msg.String() {
	case "esc", "ctrl+c":
		f.cmdActive = false
		return nil
	case "backspace":
		if f.cmdBuf == "" {
			f.cmdActive = false
		} else {
			r := []rune(f.cmdBuf)
			f.cmdBuf = string(r[:len(r)-1])
		}
		return nil
	case "enter":
		f.cmdActive = false
		switch strings.TrimSpace(f.cmdBuf) {
		case "w", "wq", "x":
			return m.submitForm()
		case "q":
			m.closeForm(false)
		case "q!":
			m.closeForm(true)
		default:
			f.msg, f.msgErr = "Not a command: "+f.cmdBuf+"  (use :w, :q, :q!)", true
		}
		return nil
	}
	if msg.Type == tea.KeyRunes || msg.Type == tea.KeySpace {
		f.cmdBuf += string(msg.Runes)
	}
	return nil
}

func (m *Model) closeForm(force bool) {
	if !force && m.formDirty() {
		m.form.msg, m.form.msgErr = "Unsaved changes: :w to save, :q! to discard", true
		return
	}
	m.mode = modeList
}

func (m *Model) submitForm() tea.Cmd {
	e := m.formEntry()
	if strings.TrimSpace(e.Name) == "" {
		m.form.msg, m.form.msgErr = "Name is required", true
		m.focusField(fName)
		return nil
	}
	e.Group = m.canonicalGroup(e.Group)
	err := m.mutate(func() error {
		if m.form.oldName == "" {
			return m.v.Add(e)
		}
		return m.v.Update(m.form.oldName, e)
	})
	if err != nil {
		m.form.msg, m.form.msgErr = err.Error(), true
		return nil
	}
	m.mode = modeList
	m.refilter(strings.TrimSpace(e.Name))
	return m.setStatus("Saved: "+strings.TrimSpace(e.Name), false)
}

// ================================================================ editor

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
	if err := m.mutate(func() error { return m.v.Update(msg.oldName, e) }); err != nil {
		return m.setStatus("Edit discarded: "+err.Error(), true)
	}
	m.refilter(e.Name)
	return m.setStatus("Saved: "+e.Name, false)
}

// ================================================================ helpers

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

// Layout: box top, table header, separator, rows..., box bottom, statusline,
// command line.
func (m *Model) boxInnerHeight() int {
	h := m.height - 4
	if h < 3 {
		h = 3
	}
	return h
}

// rows is how many entries fit: each takes a line plus a divider line, under a
// title line, top border, header and header divider, with the statusline and
// command line below.
func (m *Model) rows() int {
	r := (m.height - 6) / 2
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

// ================================================================ view
//
// Only ANSI colors 0-15 are used for text, so the UI follows your terminal
// theme; the selection/statusline backgrounds adapt to light or dark themes.

var (
	cAccent   = lipgloss.Color("6")
	cBorder   = lipgloss.Color("8")
	cSecret   = lipgloss.Color("5")
	cRevealed = lipgloss.Color("3")
	cOK       = lipgloss.Color("2")
	cErr      = lipgloss.Color("1")
	cSelBg    = lipgloss.AdaptiveColor{Light: "254", Dark: "237"}
	cBarBg    = lipgloss.AdaptiveColor{Light: "253", Dark: "236"}

	groupPalette = []lipgloss.Color{"4", "2", "3", "5", "6", "12", "10", "11", "13", "14"}

	sBorder = lipgloss.NewStyle().Foreground(cBorder)
	sTitle  = lipgloss.NewStyle().Foreground(cAccent).Bold(true)
	sHeader = lipgloss.NewStyle().Foreground(cAccent).Bold(true)
	sDim    = lipgloss.NewStyle().Faint(true)
	sOK     = lipgloss.NewStyle().Foreground(cOK)
	sErr    = lipgloss.NewStyle().Foreground(cErr).Bold(true)
	sKey    = lipgloss.NewStyle().Foreground(cAccent).Bold(true)
)

func groupColor(g string) lipgloss.Color {
	h := fnv.New32a()
	h.Write([]byte(strings.ToLower(g)))
	return groupPalette[h.Sum32()%uint32(len(groupPalette))]
}

func (m *Model) View() string {
	var title, right string
	var body []string
	switch m.mode {
	case modeForm:
		title, body = m.formTitle(), m.formBody()
	case modeHelp:
		title, body = "help", m.helpBody()
	default:
		return m.listView() + "\n" + m.bottom()
	}
	return m.box(title, right, body) + "\n" + m.bottom()
}

// bottom is the statusline and command line, cut to the terminal width so
// they never wrap and push the table up.
func (m *Model) bottom() string {
	return ansi.Truncate(m.statusline(), m.width, "") + "\n" + ansi.Truncate(m.cmdline(), m.width, "…")
}

func (m *Model) innerWidth() int {
	w := m.width - 2
	if w < 30 {
		w = 30
	}
	return w
}

// fit truncates or pads an ANSI string to exactly w cells.
func fit(s string, w int) string {
	if ansi.StringWidth(s) > w {
		s = ansi.Truncate(s, w, "…")
	}
	return s + strings.Repeat(" ", max(0, w-ansi.StringWidth(s)))
}

func (m *Model) box(title, right string, body []string) string {
	w := m.innerWidth()
	left := sBorder.Render("╭─ ") + sTitle.Render(title) + " "
	rt := sBorder.Render("─╮")
	if right != "" {
		rt = " " + right + " " + rt
	}
	fill := w + 2 - ansi.StringWidth(left) - ansi.StringWidth(rt)
	var b strings.Builder
	b.WriteString(left + sBorder.Render(strings.Repeat("─", max(0, fill))) + rt + "\n")
	side := sBorder.Render("│")
	for i := 0; i < m.boxInnerHeight(); i++ {
		line := ""
		if i < len(body) {
			line = body[i]
		}
		b.WriteString(side + fit(line, w) + side + "\n")
	}
	b.WriteString(sBorder.Render("╰" + strings.Repeat("─", w) + "╯"))
	return b.String()
}

func (m *Model) columnWidths() (groupW, nameW, valW int) {
	avail := max(40, m.width) - 10 // 4 borders + 1 space either side of 3 cells
	groupW, nameW = runewidth.StringWidth("GROUP"), runewidth.StringWidth("NAME")
	for _, e := range m.v.Entries {
		groupW = max(groupW, runewidth.StringWidth(e.Group))
		nameW = max(nameW, runewidth.StringWidth(e.Name))
	}
	groupW = min(groupW, max(5, avail*22/100))
	nameW = min(nameW, max(4, avail*38/100))
	valW = max(4, avail-groupW-nameW)
	return
}

func cell(s string, w int) string {
	return runewidth.FillRight(runewidth.Truncate(s, w, "…"), w)
}

// hline draws a table border line, e.g. ├────┼────┤, for the given columns.
func hline(left, mid, right, fill string, widths ...int) string {
	parts := make([]string, len(widths))
	for i, w := range widths {
		parts[i] = strings.Repeat(fill, w+2)
	}
	return sBorder.Render(left + strings.Join(parts, mid) + right)
}

// listView is the title line plus a full grid table:
//
//	╭─────────┬──────────┬───────╮
//	│ GROUP   │ NAME     │ VALUE │
//	╞═════════╪══════════╪═══════╡
//	│ prod    │ aks-prod │ ...   │
//	├─────────┼──────────┼───────┤
//	│ prod    │ db-pw    │ ****  │
//	╰─────────┴──────────┴───────╯
func (m *Model) listView() string {
	gw, nw, vw := m.columnWidths()
	v := sBorder.Render("│")

	count := fmt.Sprintf("%d entries", len(m.v.Entries))
	if m.filter.Value() != "" {
		count = fmt.Sprintf("%d of %d entries", len(m.visible), len(m.v.Entries))
	}
	pill := lipgloss.NewStyle().Background(cAccent).Foreground(lipgloss.Color("0")).Bold(true).Render(" vaultui ")
	lines := []string{pill + "  " + sDim.Render(count)}

	head := func(s string, w int) string { return " " + sHeader.Render(cell(s, w)) + " " }
	lines = append(lines,
		hline("╭", "┬", "╮", "─", gw, nw, vw),
		v+head("GROUP", gw)+v+head("NAME", nw)+v+head("VALUE", vw)+v,
	)

	msg := ""
	switch {
	case len(m.v.Entries) == 0:
		msg = sDim.Render("No entries yet.") + " Press " + sKey.Render("a") + " to add one, " + sKey.Render("?") + " for help."
	case len(m.visible) == 0:
		msg = sDim.Render("No matches for ") + "/" + m.filter.Value()
	}
	if msg != "" {
		span := gw + nw + vw + 8
		lines = append(lines,
			hline("╞", "╧", "╡", "═", gw, nw, vw),
			v+fit(" "+msg, span)+v,
			hline("╰", "─", "╯", "─", gw, nw, vw),
		)
	} else {
		lines = append(lines, hline("╞", "╪", "╡", "═", gw, nw, vw))
		end := min(m.offset+m.rows(), len(m.visible))
		for vi := m.offset; vi < end; vi++ {
			lines = append(lines, m.row(m.v.Entries[m.visible[vi]], vi == m.cursor, gw, nw, vw))
			if vi < end-1 {
				lines = append(lines, hline("├", "┼", "┤", "─", gw, nw, vw))
			}
		}
		lines = append(lines, hline("╰", "┴", "╯", "─", gw, nw, vw))
	}

	// keep the statusline pinned to the bottom
	for len(lines) < m.height-2 {
		lines = append(lines, "")
	}
	return strings.Join(lines, "\n")
}

func (m *Model) row(e vault.Entry, sel bool, gw, nw, vw int) string {
	base := lipgloss.NewStyle()
	if sel {
		base = base.Background(cSelBg)
	}
	v := sBorder.Render("│")
	pad := base.Render(" ")
	lead := pad
	if sel {
		lead = base.Foreground(cAccent).Bold(true).Render("▌")
	}

	group := base.Foreground(groupColor(e.Group)).Render(cell(e.Group, gw))
	if e.Group == "" {
		group = base.Faint(true).Render(cell("-", gw))
	}

	nameStyle := base
	if sel {
		nameStyle = nameStyle.Bold(true)
	}
	name := nameStyle.Render(cell(e.Name, nw))

	valStyle := base
	val := e.Value
	switch {
	case e.Secret && !m.revealed[strings.ToLower(e.Name)]:
		val, valStyle = mask, base.Foreground(cSecret)
	case e.Secret:
		valStyle = base.Foreground(cRevealed)
	}
	if first, _, multi := strings.Cut(val, "\n"); multi {
		val = first + " ↵"
	}
	return v + lead + group + pad + v + pad + name + pad + v + pad + valStyle.Render(cell(val, vw)) + pad + v
}

func (m *Model) modeLabel() (string, lipgloss.TerminalColor) {
	switch m.mode {
	case modeFilter:
		return "FILTER", lipgloss.Color("3")
	case modeConfirmDelete:
		return "DELETE", lipgloss.Color("1")
	case modeHelp:
		return "HELP", lipgloss.Color("5")
	case modeForm:
		switch {
		case m.form.cmdActive:
			return "COMMAND", lipgloss.Color("5")
		case m.form.insert:
			return "INSERT", lipgloss.Color("2")
		}
	}
	return "NORMAL", lipgloss.Color("4")
}

func (m *Model) statusline() string {
	label, color := m.modeLabel()
	pill := lipgloss.NewStyle().Background(color).Foreground(lipgloss.Color("0")).Bold(true).Render(" " + label + " ")
	bar := lipgloss.NewStyle().Background(cBarBg)

	path := m.v.Path
	if home, err := os.UserHomeDir(); err == nil && strings.HasPrefix(path, home) {
		path = "~" + strings.TrimPrefix(path, home)
	}
	pos := "0/0"
	if len(m.visible) > 0 {
		pos = fmt.Sprintf("%d/%d", m.cursor+1, len(m.visible))
	}
	if m.mode == modeForm {
		pos = fmt.Sprintf("field %d/%d", m.form.focus+1, numFields)
	}
	right := bar.Render(" ? help ") + lipgloss.NewStyle().Background(color).Foreground(lipgloss.Color("0")).Render(" "+pos+" ")

	room := m.width - ansi.StringWidth(pill) - ansi.StringWidth(right) - 2
	mid := bar.Render(" " + ansi.Truncate(path, max(0, room), "…"))
	fill := m.width - ansi.StringWidth(pill) - ansi.StringWidth(mid) - ansi.StringWidth(right)
	return pill + mid + bar.Render(strings.Repeat(" ", max(0, fill))) + right
}

func hints(pairs ...string) string {
	parts := make([]string, 0, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		parts = append(parts, sKey.Render(pairs[i])+" "+sDim.Render(pairs[i+1]))
	}
	return " " + strings.Join(parts, sDim.Render(" · "))
}

func (m *Model) cmdline() string {
	switch {
	case m.mode == modeConfirmDelete:
		return sErr.Render(fmt.Sprintf(" Delete %q? ", m.selectedName())) + sDim.Render("y/N")
	case m.mode == modeFilter:
		return " " + m.filter.View()
	case m.mode == modeForm:
		f := m.form
		switch {
		case f.cmdActive:
			return " :" + f.cmdBuf + lipgloss.NewStyle().Reverse(true).Render(" ")
		case f.msg != "" && f.msgErr:
			return " " + sErr.Render(f.msg)
		case f.msg != "":
			return " " + sDim.Render(f.msg)
		case f.insert && len(m.shownSuggestions()) > 0:
			return hints("tab", "accept group", "ctrl+n/p", "choose", "esc", "normal", "⏎", "done")
		case f.insert:
			return hints("esc", "normal", "tab", "next field", "⏎", "done")
		}
		return hints("j/k", "move", "i", "insert", "p", "paste", "space", "toggle secret", "⏎ :w", "save", ":q", "cancel")
	case m.status != "" && m.statusErr:
		return " " + sErr.Render(m.status)
	case m.status != "":
		return " " + sOK.Render("✓ "+m.status)
	case m.filter.Value() != "":
		return " " + sKey.Render("/") + m.filter.Value() + sDim.Render("   esc clear")
	case m.mode == modeHelp:
		return hints("any key", "back")
	}
	return hints("y", "copy", "⏎", "copy+quit", "p", "paste", "/", "filter", "a", "add", "e", "edit", "dd", "delete", "u", "undo", "q", "quit")
}

func (m *Model) formTitle() string {
	if m.form.oldName == "" {
		return "add entry"
	}
	return "edit · " + m.form.oldName
}

func (m *Model) formBody() []string {
	f := &m.form
	inputW := m.innerWidth() - 14
	labels := [numFields]string{"Group", "Name", "Value", "Secret"}
	lines := []string{""}
	for i, l := range labels {
		marker, label := "   ", sDim.Render(runewidth.FillRight(l, 9))
		if f.focus == i {
			marker = sKey.Render(" ▌ ")
			label = sKey.Render(runewidth.FillRight(l, 9))
		}
		var val string
		if i == fSecret {
			if f.secret {
				val = lipgloss.NewStyle().Foreground(cSecret).Bold(true).Render("[x]") + " yes, show as **** in the list"
			} else {
				val = sDim.Render("[ ] no")
			}
		} else {
			f.inputs[i].Width = inputW
			val = f.inputs[i].View()
		}
		lines = append(lines, marker+label+val)
		if i == fGroup {
			sugs := m.shownSuggestions()
			if g := strings.TrimSpace(f.inputs[fGroup].Value()); g != "" && !m.groupExists(g) && len(sugs) == 0 {
				lines = append(lines, strings.Repeat(" ", 12)+lipgloss.NewStyle().Foreground(cRevealed).Render("+ new group")+sDim.Render(" (no entry uses it yet, check for a typo)"))
			}
			lines = append(lines, m.suggestionBox()...)
		}
		lines = append(lines, "")
	}
	return lines
}

func (m *Model) groupExists(g string) bool {
	for _, s := range m.groups() {
		if strings.EqualFold(s.name, g) {
			return true
		}
	}
	return false
}

// suggestionBox draws the group dropdown under the Group field.
func (m *Model) suggestionBox() []string {
	sugs := m.shownSuggestions()
	if len(sugs) == 0 {
		return nil
	}
	nameW := 12
	for _, s := range sugs {
		nameW = max(nameW, runewidth.StringWidth(s.name))
	}
	nameW = min(nameW, m.innerWidth()-24)
	idx := min(m.form.sugIdx, len(sugs)-1)
	indent := strings.Repeat(" ", 12)
	inner := nameW + 7 // "▌" + name + " " + count(4) + " "
	lines := []string{indent + sBorder.Render("┌"+strings.Repeat("─", inner)+"┐")}
	for i, s := range sugs {
		st := lipgloss.NewStyle()
		lead := st.Render(" ")
		if i == idx {
			st = st.Background(cSelBg)
			lead = st.Foreground(cAccent).Bold(true).Render("▌")
		}
		name := st.Foreground(groupColor(s.name)).Bold(i == idx).Render(cell(s.name, nameW))
		count := st.Faint(true).Render(fmt.Sprintf(" %4d ", s.count))
		lines = append(lines, indent+sBorder.Render("│")+lead+name+count+sBorder.Render("│"))
	}
	lines = append(lines, indent+sBorder.Render("└"+strings.Repeat("─", inner)+"┘"))
	return lines
}

func (m *Model) helpBody() []string {
	sections := []struct {
		title string
		keys  [][2]string
	}{
		{"Move", [][2]string{{"j / k", "down / up"}, {"gg / G", "top / bottom"}, {"ctrl+d / ctrl+u", "half page"}, {"/", "filter by group or name (⏎ keep, esc clear)"}}},
		{"Copy", [][2]string{{"y", "copy value, stay open"}, {"⏎", "copy value and quit"}, {"Y", "copy name"}, {"v", "show / hide a secret"}}},
		{"Paste & undo", [][2]string{{"p", "paste clipboard as the row's value"}, {"u", "undo last change"}, {"ctrl+r", "redo"}}},
		{"Change", [][2]string{{"a", "add entry"}, {"e", "edit entry (multi-line values open $EDITOR)"}, {"E", "edit entry in $EDITOR"}, {"dd", "delete entry"}}},
		{"In the form", [][2]string{{"j / k", "move between fields"}, {"i a A I", "insert (S or cc clears the field)"}, {"esc", "back to normal"}, {"p", "paste clipboard into field"}, {"tab", "accept group suggestion"}, {"space", "toggle secret"}, {"⏎ / :w", "save"}, {"q / :q / :q!", "cancel (:q! discards changes)"}}},
	}
	render := func(from, to int) []string {
		var out []string
		for _, s := range sections[from:to] {
			out = append(out, "  "+sHeader.Render(s.title))
			for _, k := range s.keys {
				out = append(out, "    "+sKey.Render(runewidth.FillRight(k[0], 14))+k[1])
			}
			out = append(out, "")
		}
		return out
	}
	if m.innerWidth() < 100 {
		return append([]string{""}, render(0, len(sections))...)
	}
	// two columns side by side
	left, right := render(0, 3), render(3, len(sections))
	colW := m.innerWidth() / 2
	lines := []string{""}
	for i := 0; i < max(len(left), len(right)); i++ {
		l, r := "", ""
		if i < len(left) {
			l = left[i]
		}
		if i < len(right) {
			r = right[i]
		}
		lines = append(lines, fit(l, colW)+r)
	}
	return lines
}
