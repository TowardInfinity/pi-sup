package gate

import (
	"encoding/json"
	"os"
	"os/exec"
	"reflect"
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

// The gate itself, run in node with a stub pi: what each answer value makes pi do.
func TestGateDecisionsInNode(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node")
	}
	path, err := Install(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cases := []string{
		AllowOnce,
		Deny,
		Deny + ReasonSep + "use the edit tool",
		DenyStop + ReasonSep + "off track",
		AllowOnce + ReasonSep + "sneaky", // text after an allow is unknown, so it blocks
		"",
	}
	arg, _ := json.Marshal(cases)
	out, err := exec.Command(node, "testdata/run-gate.mjs", path, string(arg)).CombinedOutput()
	if err != nil {
		if strings.Contains(string(out), "Unknown file extension") || strings.Contains(string(out), "ERR_UNKNOWN_FILE_EXTENSION") {
			t.Skip("this node cannot load TypeScript")
		}
		t.Fatalf("node: %v\n%s", err, out)
	}
	var got []map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("bad output %q: %v", out, err)
	}
	want := []map[string]any{
		nil,
		{"block": true, "reason": "The supervisor denied this command."},
		{"block": true, "reason": "The supervisor denied this command. The supervisor's reason: use the edit tool"},
		{"block": true, "terminate": true, "reason": "The supervisor denied this command and stopped the run. The supervisor's reason: off track"},
		{"block": true, "reason": "The supervisor denied this command."},
		{"block": true, "reason": "The supervisor denied this command."},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %v\nwant %v", got, want)
	}
}
