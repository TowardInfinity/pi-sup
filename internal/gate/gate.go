// Package gate is pi-sup's own pi extension: it turns every shell command pi wants to run into a
// dialog with fixed labels, so pi-sup needs no third-party extension and never has to guess
// what an option means.
package gate

import (
	_ "embed"
	"os"
	"path/filepath"
	"strings"
)

//go:embed pi-sup-gate.ts
var source []byte

// The contract with pi-sup-gate.ts.
const (
	TitlePrefix  = "pi-sup gate: "
	AllowOnce    = "Allow once"
	AllowSession = "Allow for session"
	Deny         = "Deny"
	DenyStop     = "Deny and stop"
	// ReasonSep joins a deny label and the supervisor's reason in one answer value.
	ReasonSep = "\n\n"
)

// Options is the option list every gate dialog carries, in order.
var Options = []string{AllowOnce, AllowSession, Deny, DenyStop}

// Owns reports whether a dialog came from this gate: the title prefix and the exact options.
func Owns(title string, options []string) bool {
	if !strings.HasPrefix(title, TitlePrefix) || len(options) != len(Options) {
		return false
	}
	for i, o := range options {
		if o != Options[i] {
			return false
		}
	}
	return true
}

// Install writes the extension into dir and returns its path. The write is atomic, so daemons
// starting at the same moment never load a half-written file.
func Install(dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "pi-sup-gate.ts")
	if cur, err := os.ReadFile(path); err == nil && string(cur) == string(source) {
		return path, nil
	}
	f, err := os.CreateTemp(dir, "pi-sup-gate.*.tmp")
	if err != nil {
		return "", err
	}
	tmp := f.Name()
	if _, err := f.Write(source); err != nil {
		f.Close()
		os.Remove(tmp)
		return "", err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return "", err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return "", err
	}
	return path, nil
}
