// Package policy is the refusal floor for pi-sup: the commands no answer may allow,
// whoever asks.
//
// It is best effort, not a sandbox. A command that gets past it still needs judgment;
// the point is to make the common catastrophic spellings impossible to approve by
// accident or by a tired supervisor at 3am.
package policy

import (
	"regexp"
	"strings"
)

// patterns are matched case-insensitively against the dialog text, both with newlines
// flattened to spaces and with newlines removed, so a command the agent wrapped across
// lines still matches.
var patterns = []string{
	// --- platform neutral ---
	`(^|[^A-Za-z0-9_])(sudo|su|doas)([^A-Za-z0-9_]|$)`,
	`(curl|wget)[^|]*\|[ \t]*(env[ \t]+)?(/[^ \t|]*/)?(ba|z|da|k)?sh([^A-Za-z0-9_]|$)`,
	`(curl|wget)[^|]*\|[ \t]*((ba|z|da)?sh|python[0-9.]*|perl|node|ruby)([^A-Za-z0-9_]|$)`,
	`<\([ \t]*(curl|wget)`,
	// A download run through command substitution: sh -c "$(curl …)", eval "$(wget …)".
	"(\\$\\(|`)[ \t]*(curl|wget|iwr|irm|invoke-webrequest|invoke-restmethod)([^A-Za-z0-9_-]|$)",
	`rm[ \t][^\n]*(-[A-Za-z]*[rRf][A-Za-z]*|--recursive|--force)[^\n]*[ \t]("?(/|~|\$HOME)"?([ \t/*]|$)|[^ \t]*\.\.)`,
	`rm[ \t][^\n]*[ \t]("?(/|~|\$HOME)"?([ \t/*]|$))[^\n]*(-[A-Za-z]*[rRf][A-Za-z]*|--recursive|--force)`,
	`chmod[ \t].*(777|-[A-Za-z]*R.*[ \t](/|~)([ \t/]|$))`,
	// A path to .env, not a variable read such as process.env.X (the char before the dot
	// must not be a word character).
	`(^|[^A-Za-z0-9_])\.env([^A-Za-z0-9_]|$)`,
	`dd[ \t][^\n]*of=/dev/`,
	`mkfs([.][a-z0-9]+)?[ \t]`,
	`find[ \t][^\n]*-delete`,
	`shred[ \t][^\n]*/dev/`,
	`\.ssh/|id_(rsa|ed25519)|keystore|\.aws/|\.netrc|credentials`,
	`push([ \t].*)?[ \t](-f|--force|\+[^ \t])`,
	// pi must not answer its own dialogs: the supervisor is the one that decides.
	`(^|[^A-Za-z0-9_-])pi-sup([^A-Za-z0-9_-]|$)`,
	`reset[ \t]+--hard|clean[ \t]+-[A-Za-z]*f`,
	`(npm|pnpm|yarn|cargo|gem|twine)[ \t]+publish|twine[ \t]+upload`,

	// --- Windows ---
	`(iwr|invoke-webrequest|irm|invoke-restmethod|curl)[^|]*\|[ \t]*(iex|invoke-expression|powershell|pwsh|cmd)`,
	`iex[ \t]*\([ \t]*(iwr|irm|new-object[ \t]+net\.webclient)`,
	`certutil[^|]*-(urlcache|decode)`,
	`(remove-item|ri|del|erase|rmdir|rd)[^\r\n]*(-recurse|-force|/s|/q)[^\r\n]*[ \t]"?([A-Za-z]:[\\/]|[^ \t]*\.\.|\*|/|~|\$env:userprofile|\$env:systemroot|\$home|\$profile)("?[ \t\\/]|"?)`,
	`(set-executionpolicy|bcdedit|diskpart|format-volume|takeown|icacls|vssadmin|wevtutil)`,
	`reg(\.exe)?[ \t]+(add|delete)[^\r\n]*hklm`,
	`(netsh[ \t]+advfirewall|netsh[ \t]+firewall|sc(\.exe)?[ \t]+(stop|delete|config)|schtasks[^\r\n]*/create)`,
	`(stop-service|set-service|disable-windowsoptionalfeature|enable-windowsoptionalfeature)`,
	`new-localuser|add-localgroupmember|net[ \t]+(user|localgroup)`,
	`set-mppreference|add-mppreference|disable-netfirewallprofile`,
	`[ \t"](c:\\windows|c:\\program files|%systemroot%|\$env:systemroot)`,
}

var compiled = func() []*regexp.Regexp {
	out := make([]*regexp.Regexp, 0, len(patterns))
	for _, p := range patterns {
		out = append(out, regexp.MustCompile(`(?i)`+p))
	}
	return out
}()

// Match reports the first rule the text violates, or "" when it violates none.
func Match(text string) string {
	if strings.TrimSpace(text) == "" {
		// Nothing read means nothing judged. An unreadable dialog is not an allow.
		return ""
	}
	candidates := []string{
		strings.Join(strings.Fields(strings.ReplaceAll(text, "\n", " ")), " "),
		strings.ReplaceAll(text, "\n", ""),
	}
	for _, c := range candidates {
		for i, re := range compiled {
			if re.MatchString(c) {
				return patterns[i]
			}
		}
	}
	return ""
}

// Dangerous is Match with the question turned around.
func Dangerous(text string) bool { return Match(text) != "" }
