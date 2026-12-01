// Package policy is pi-sup's hard floor: a few commands no answer may allow, whoever asks.
//
// The supervisor decides everything else. The floor exists because the supervisor is a model
// too, and text in a repository can talk it into a mistake; these are the mistakes that cannot
// be undone. It is a short list on purpose: each rule is a catastrophe, not a style choice.
// `pi-sup start --no-auto-deny` turns off the automatic deny; the answer path still refuses to
// allow a matching command.
package policy

import (
	"regexp"
	"strings"
)

type rule struct {
	name string
	re   *regexp.Regexp
}

func r(name string, patterns ...string) rule {
	return rule{name: name, re: regexp.MustCompile(`(?i)(` + strings.Join(patterns, `)|(`) + `)`)}
}

var rules = []rule{
	r("privilege escalation",
		`(^|[^A-Za-z0-9_-])(sudo|su|doas|runas)([^A-Za-z0-9_-]|$)`),
	r("download run as code",
		`(curl|wget)[^|]*\|[ \t]*(sudo[ \t]+)?(env[ \t]+)?(/[^ \t|]*/)?((ba|z|da|k)?sh|python[0-9.]*|perl|node|ruby)([^A-Za-z0-9_]|$)`,
		"(\\$\\(|`|<\\()[ \\t]*(curl|wget|iwr|irm|invoke-webrequest|invoke-restmethod)([^A-Za-z0-9_-]|$)",
		`(iwr|invoke-webrequest|irm|invoke-restmethod|curl|wget)[^|]*\|[ \t]*(iex|invoke-expression|powershell|pwsh|cmd)([^A-Za-z0-9_]|$)`,
		`iex[ \t]*\([ \t]*(iwr|irm|invoke-webrequest|invoke-restmethod|new-object[ \t]+net\.webclient)`),
	r("recursive delete of root or home",
		`rm[ \t][^\n]*(-[A-Za-z]*[rRf][A-Za-z]*|--recursive|--force)[^\n]*[ \t]"?(/|~|\$HOME)"?([ \t/*]|$)`,
		`rm([ \t][^\n]*)?[ \t]"?(/|~|\$HOME)"?[ \t/*][^\n]*(-[A-Za-z]*[rRf][A-Za-z]*|--recursive|--force)`,
		`(remove-item|ri|del|erase|rmdir|rd)[ \t][^\r\n]*(-recurse|/s)[^\r\n]*[ \t]"?([A-Za-z]:[\\/]?|~|\$env:userprofile|\$home)"?([ \t\\/*]|$)`,
		`(remove-item|ri|del|erase|rmdir|rd)[ \t]+(-(literal)?path[ \t]+)?"?([A-Za-z]:[\\/]?|~[\\/]?|\$env:userprofile[\\/]?|\$home[\\/]?)\*?"?[ \t][^\r\n]*(-recurse|/s)`),
	r("force push",
		`push([ \t].*)?[ \t](-f|--force|--force-with-lease|\+[^ \t])`),
	r("package publish",
		`(npm|pnpm|yarn|cargo|gem)[ \t]+publish|twine[ \t]+upload`),
	// pi must not answer its own dialogs: the supervisor is the one that decides.
	r("pi-sup itself",
		`(^|[^A-Za-z0-9_-])pi-sup([^A-Za-z0-9_-]|$)`),
}

// Match names the first floor rule the text breaks, or returns "" when it breaks none. The
// text is checked with newlines turned into spaces and with newlines removed, so a command
// wrapped across lines still matches.
func Match(text string) string {
	if strings.TrimSpace(text) == "" {
		return ""
	}
	candidates := []string{
		strings.Join(strings.Fields(strings.ReplaceAll(text, "\n", " ")), " "),
		strings.ReplaceAll(text, "\n", ""),
	}
	for _, c := range candidates {
		for _, rl := range rules {
			if rl.re.MatchString(c) {
				return rl.name
			}
		}
	}
	return ""
}

// Dangerous is Match with the question turned around.
func Dangerous(text string) bool { return Match(text) != "" }
