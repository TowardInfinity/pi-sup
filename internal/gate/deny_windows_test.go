//go:build windows

package gate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// On Windows the worker dir is C:\..., while Git Bash writes paths as /c/..., C:/... or a quoted
// C:\.... A path outside the repo must still ask in every spelling.
func TestDenylistWindowsPaths(t *testing.T) {
	dir := t.TempDir()
	home, _ := os.UserHomeDir()
	posixHome := "/" + strings.ToLower(home[:1]) + filepath.ToSlash(home[2:]) // C:\Users\x -> /c/Users/x
	dl := Denylist{Dir: dir}
	for _, c := range []string{
		`rm -rf /c/Windows/Temp/x`,
		`rm -rf C:/Windows/Temp/x`,
		`rm -rf 'C:\Windows\Temp\x'`,
		`echo x > /c/Windows/f`,
		`echo x > C:/Windows/f`,
		`echo x > 'C:\Windows\f'`,
		`cat ` + posixHome + `/.ssh/id_rsa`,
		`cat ` + filepath.ToSlash(home) + `/.ssh/id_rsa`,
		`cat '` + home + `\.ssh\id_rsa'`,
	} {
		if why := dl.Check(c); why == "" {
			t.Errorf("%s: ran without a dialog", c)
		}
	}
	for _, c := range []string{
		`rm -rf build`,
		`echo x > out.txt`,
		`rm -rf '` + filepath.Join(dir, "build") + `'`,
		`echo x > '` + filepath.Join(dir, "out.txt") + `'`,
		`echo x > ` + filepath.ToSlash(filepath.Join(dir, "out.txt")),
	} {
		if why := dl.Check(c); why != "" {
			t.Errorf("%s: asks (%s), but it stays in the repo", c, why)
		}
	}
}
