// The secrets pass, line by line. Bulk upload was bound by it: the patterns that start with
// tokenStart have no literal prefix for Go's regexp to scan for, so each runs a full match attempt at
// every byte, about 1 MB/s for the whole list. Here a pattern runs only on lines that contain a
// literal every match of it must contain, which most lines do not.
//
// The result is identical to running each pattern over the whole text in order: no secrets pattern
// can match across a newline, so each line sees exactly what the whole-text pass would show it. Two
// exceptions are taken out by secretsLineSafe: private_key spans lines by design, and the
// credential value accepts a backslash before any character, a newline included. Text with either
// goes the whole-text way. TestRedactByLineMatchesWholeText holds the equivalence.
package main

import (
	"regexp"
	"strings"
)

// redactByLine is a variable only so the equivalence test can run the whole-text pass.
var redactByLine = true

func secretsLineSafe(s string) bool {
	return !strings.Contains(s, "PRIVATE KEY-----") && !strings.Contains(s, "\\\n")
}

// secretLiterals: for each label, strings at least one of which every match contains. `lower`
// entries are matched against the ASCII-lowercased line (the credential keywords are
// case-insensitive). A label missing here always runs, so a new pattern is safe by default.
var secretLiterals = map[string]struct {
	any   []string
	lower bool
}{
	"openai_key":    {any: []string{"sk-"}},
	"aws_key":       {any: []string{"AKIA"}},
	"github_token":  {any: []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_"}},
	"slack_token":   {any: []string{"xox"}},
	"jwt":           {any: []string{"eyJ"}},
	"gcp_key":       {any: []string{"AIza"}},
	"stripe_key":    {any: []string{"_live_", "_test_"}},
	"docker_pat":    {any: []string{"dckr_pat_"}},
	"npm_token":     {any: []string{"npm_"}},
	"sendgrid_key":  {any: []string{"SG."}},
	"hf_token":      {any: []string{"hf_"}},
	"gitlab_pat":    {any: []string{"glpat-"}},
	"pypi_token":    {any: []string{"pypi-AgEI"}},
	"telegram_bot":  {any: []string{":AA"}},
	"slack_webhook": {any: []string{"hooks.slack.com"}},
	"azure_key":     {any: []string{"AccountKey="}},
	"conn_password": {any: []string{"://"}},
	// every keyword nocase() expands contains one of these: secret_key, client_secret, secret ->
	// secret; private_key -> private; access_key, access_token -> access; auth_token, refresh_token ->
	// token; api_key -> api; password, passwd -> passw.
	"credential": {any: []string{"secret", "private", "access", "token", "api", "passw"}, lower: true},
}

func lowerASCII(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

func redactSecretsByLine(s string, replace func(re *regexp.Regexp, label, in string) string) string {
	var out strings.Builder
	out.Grow(len(s))
	for len(s) > 0 {
		i := strings.IndexByte(s, '\n')
		line := s
		if i >= 0 {
			line, s = s[:i+1], s[i+1:]
		} else {
			s = ""
		}
		low := ""
		for _, pat := range secretPatterns {
			if lit, ok := secretLiterals[pat.label]; ok {
				hay := line
				if lit.lower {
					if low == "" {
						low = lowerASCII(line)
					}
					hay = low
				}
				hit := false
				for _, l := range lit.any {
					if strings.Contains(hay, l) {
						hit = true
						break
					}
				}
				if !hit {
					continue
				}
			}
			next := replace(pat.re, pat.label, line)
			if next != line {
				line, low = next, ""
			}
		}
		out.WriteString(line)
	}
	return out.String()
}
