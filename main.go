// Command vaultui is a local, keyboard-driven list of saved values that you
// can copy to the clipboard without leaving the terminal.
package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/mattn/go-runewidth"

	"vaultui/internal/sys"
	"vaultui/internal/tui"
	"vaultui/internal/vault"
)

var version = "dev"

const usage = `vaultui - copy saved values without leaving the terminal

Usage:
  vaultui [--file PATH]              open the interactive list
  vaultui [--file PATH] get NAME     print a value (no trailing newline when piped)
  vaultui [--file PATH] ls           list entries (secrets hidden)
  vaultui [--file PATH] edit         edit the whole vault file in $EDITOR
  vaultui version

Vault file: --file, else $VAULTUI_FILE, else ~/.config/vaultui/vault.yaml
Inside the list press ? for keys.
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	file, rest, err := parseFlags(args)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(stdout, usage)
		return 0
	}
	if err != nil {
		fmt.Fprintf(stderr, "vaultui: %v\n\n%s", err, usage)
		return 2
	}

	cmd := ""
	if len(rest) > 0 {
		cmd = rest[0]
		// allow flags after the subcommand too: vaultui get --file x NAME
		f2, r2, err := parseFlags(rest[1:])
		if err != nil {
			fmt.Fprintf(stderr, "vaultui: %v\n", err)
			return 2
		}
		if f2 != "" {
			file = f2
		}
		rest = r2
	}

	switch cmd {
	case "version":
		fmt.Fprintln(stdout, "vaultui", version)
		return 0
	case "help":
		fmt.Fprint(stdout, usage)
		return 0
	}

	if file == "" {
		if file, err = vault.DefaultPath(); err != nil {
			return fail(stderr, err)
		}
	}
	v, err := vault.Open(file)
	if err != nil {
		return fail(stderr, err)
	}

	switch cmd {
	case "":
		return runTUI(v, stderr)
	case "get":
		if len(rest) != 1 {
			fmt.Fprint(stderr, "usage: vaultui get NAME\n")
			return 2
		}
		e, err := v.Get(rest[0])
		if err != nil {
			return fail(stderr, err)
		}
		fmt.Fprint(stdout, e.Value)
		if isTerminal(stdout) {
			fmt.Fprintln(stdout)
		}
		return 0
	case "ls":
		return runLs(v, stdout)
	case "edit":
		return runEdit(v, stdout, stderr)
	}
	fmt.Fprintf(stderr, "vaultui: unknown command %q\n\n%s", cmd, usage)
	return 2
}

func parseFlags(args []string) (file string, rest []string, err error) {
	fs := flag.NewFlagSet("vaultui", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&file, "file", "", "vault file")
	fs.StringVar(&file, "f", "", "vault file")
	if err := fs.Parse(args); err != nil {
		return "", nil, err
	}
	return file, fs.Args(), nil
}

func fail(stderr io.Writer, err error) int {
	fmt.Fprintf(stderr, "vaultui: %v\n", err)
	return 1
}

func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

func runTUI(v *vault.Vault, stderr io.Writer) int {
	m := tui.New(v, tui.Deps{Copy: sys.Copy, Paste: sys.Paste, EditorCmd: sys.EditorCmd})
	if _, err := tea.NewProgram(m, tea.WithAltScreen()).Run(); err != nil {
		return fail(stderr, err)
	}
	if m.CopiedOnQuit != "" {
		fmt.Fprintf(stderr, "✓ Copied: %s\n", m.CopiedOnQuit)
	}
	return 0
}

func runLs(v *vault.Vault, stdout io.Writer) int {
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tGROUP\tVALUE")
	for _, e := range v.Entries {
		val := e.Value
		if e.Secret {
			val = "****"
		} else if first, _, multi := strings.Cut(val, "\n"); multi {
			val = first + " ↵"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\n", e.Name, e.Group, runewidth.Truncate(val, 60, "…"))
	}
	tw.Flush()
	return 0
}

// runEdit opens a private copy of the vault in $EDITOR and only writes it back
// once it is valid YAML with unique names (like visudo).
func runEdit(v *vault.Vault, stdout, stderr io.Writer) int {
	orig, err := os.ReadFile(v.Path)
	if err != nil {
		return fail(stderr, err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(v.Path), ".vault-edit-*.yaml")
	if err != nil {
		return fail(stderr, err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	_ = tmp.Chmod(0o600)
	if _, err := tmp.Write(orig); err != nil {
		tmp.Close()
		return fail(stderr, err)
	}
	tmp.Close()

	in := bufio.NewReader(os.Stdin)
	for {
		if err := sys.EditorCmd(tmpName).Run(); err != nil {
			return fail(stderr, fmt.Errorf("editor: %w", err))
		}
		data, err := os.ReadFile(tmpName)
		if err != nil {
			return fail(stderr, err)
		}
		if string(data) == string(orig) {
			fmt.Fprintln(stdout, "No changes.")
			return 0
		}
		err = v.WriteRaw(data)
		if err == nil {
			fmt.Fprintf(stdout, "Saved %d entries to %s\n", len(v.Entries), v.Path)
			return 0
		}
		fmt.Fprintf(stderr, "vaultui: invalid vault: %v\nRe-open editor? [Y/n] ", err)
		ans, _ := in.ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(ans)); a == "n" || a == "no" {
			fmt.Fprintln(stderr, "Changes discarded.")
			return 1
		}
	}
}
