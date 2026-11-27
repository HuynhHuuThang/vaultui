// Package sys wraps the OS integrations: the clipboard and the user's editor.
package sys

import (
	"os"
	"os/exec"
	"strings"
)

// Copy puts s on the macOS clipboard via pbcopy.
func Copy(s string) error {
	cmd := exec.Command("pbcopy")
	cmd.Stdin = strings.NewReader(s)
	return cmd.Run()
}

// EditorCmd returns a command that opens path in $VISUAL, $EDITOR, nvim or vi
// (first one found). The editor string may contain arguments, e.g. "code -w".
func EditorCmd(path string) *exec.Cmd {
	editor := os.Getenv("VISUAL")
	if editor == "" {
		editor = os.Getenv("EDITOR")
	}
	if editor == "" {
		editor = "vi"
		if _, err := exec.LookPath("nvim"); err == nil {
			editor = "nvim"
		}
	}
	cmd := exec.Command("sh", "-c", editor+` "$1"`, "vaultui-editor", path)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd
}

// Paste returns the macOS clipboard contents via pbpaste.
func Paste() (string, error) {
	out, err := exec.Command("pbpaste").Output()
	return string(out), err
}
