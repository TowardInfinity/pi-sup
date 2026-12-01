package gate

import (
	"os"
	"strings"
	"testing"
)

// The TypeScript file and the Go constants are one contract in two languages.
func TestExtensionUsesTheGoLabels(t *testing.T) {
	src := string(source)
	for _, s := range append([]string{TitlePrefix}, Options...) {
		if !strings.Contains(src, `"`+s+`"`) {
			t.Errorf("pi-sup-gate.ts does not contain %q", s)
		}
	}
}

func TestOwns(t *testing.T) {
	if !Owns(TitlePrefix+"bash\n\nls", Options) {
		t.Fatal("a gate dialog was not recognised")
	}
	if Owns("Dangerous command: ls", Options) {
		t.Fatal("a dialog without the prefix is not ours")
	}
	if Owns(TitlePrefix+"bash", []string{"Allow once", "Deny"}) {
		t.Fatal("a dialog with other options is not ours")
	}
}

func TestInstallIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	p1, err := Install(dir)
	if err != nil {
		t.Fatal(err)
	}
	p2, err := Install(dir)
	if err != nil || p1 != p2 {
		t.Fatalf("second install: %q %v", p2, err)
	}
	b, _ := os.ReadFile(p1)
	if string(b) != string(source) {
		t.Fatal("installed file differs from the embedded source")
	}
}
