package gate

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// TestReplay runs every bash call in a directory of pi session logs through the gate and prints
// how many would open a dialog, and why. It reads local files only and skips unless
// PI_SUP_REPLAY names the directory: scripts/replay-gate.sh sets it. Commands are cut to 120
// characters, but they are the user's own: do not paste the output anywhere public.
func TestReplay(t *testing.T) {
	root := os.Getenv("PI_SUP_REPLAY")
	if root == "" {
		t.Skip("set PI_SUP_REPLAY to a pi sessions directory (scripts/replay-gate.sh)")
	}
	type call struct{ cwd, cmd string }
	var calls []call
	files := 0
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".jsonl") {
			return err
		}
		files++
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 1<<26)
		cwd := ""
		for sc.Scan() {
			var rec struct {
				Type    string `json:"type"`
				Cwd     string `json:"cwd"`
				Message struct {
					Content json.RawMessage `json:"content"`
				} `json:"message"`
			}
			if json.Unmarshal(sc.Bytes(), &rec) != nil {
				continue
			}
			if rec.Type == "session" {
				cwd = rec.Cwd
			}
			var content []struct {
				Type      string `json:"type"`
				Name      string `json:"name"`
				Arguments struct {
					Command string `json:"command"`
				} `json:"arguments"`
			}
			if json.Unmarshal(rec.Message.Content, &content) != nil {
				continue
			}
			for _, c := range content {
				if c.Type == "toolCall" && c.Name == "bash" && c.Arguments.Command != "" {
					calls = append(calls, call{cwd, c.Arguments.Command})
				}
			}
		}
		return sc.Err()
	})
	if err != nil {
		t.Fatal(err)
	}

	count := map[string]int{}
	example := map[string]string{}
	asked := 0
	for _, c := range calls {
		why := Denylist{Dir: c.cwd}.Check(c.cmd)
		if why == "" {
			continue
		}
		asked++
		count[why]++
		if _, ok := example[why]; !ok {
			ex := []rune(strings.Join(strings.Fields(c.cmd), " "))
			example[why] = string(ex[:min(120, len(ex))])
		}
	}
	reasons := make([]string, 0, len(count))
	for r := range count {
		reasons = append(reasons, r)
	}
	sort.Slice(reasons, func(i, j int) bool { return count[reasons[i]] > count[reasons[j]] })

	fmt.Printf("%d sessions, %d bash calls, %d would open a dialog (%.1f%%)\n",
		files, len(calls), asked, 100*float64(asked)/float64(max(1, len(calls))))
	for _, r := range reasons[:min(25, len(reasons))] {
		fmt.Printf("%6d  %s\n        e.g. %s\n", count[r], r, example[r])
	}
}
