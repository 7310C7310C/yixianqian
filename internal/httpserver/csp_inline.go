package httpserver

import (
	"crypto/sha256"
	"encoding/base64"
	"regexp"
	"strings"
)

var inlineScriptRE = regexp.MustCompile(`(?is)<script([^>]*)>(.*?)</script>`)

// inlineScriptHashes returns CSP sha256 hashes for every inline <script> block
// in body. Scripts with a src= attribute are loaded from 'self' and need no
// hash. The hash covers the exact element text bytes, matching how browsers
// apply CSP hashes to nonce-less inline scripts.
func inlineScriptHashes(body []byte) []string {
	matches := inlineScriptRE.FindAllSubmatch(body, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(matches))
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		attrs := strings.ToLower(string(m[1]))
		if strings.Contains(attrs, "src=") {
			continue
		}
		content := m[2]
		if len(content) == 0 {
			continue
		}
		sum := sha256.Sum256(content)
		hash := "sha256-" + base64.StdEncoding.EncodeToString(sum[:])
		if seen[hash] {
			continue
		}
		seen[hash] = true
		out = append(out, hash)
	}
	return out
}

// addInlineScriptHashes replaces the `script-src 'self'` token of policy with
// `script-src 'self' 'sha256-…' …`. It is a no-op when policy has no such
// token or hashes is empty, so strict pages without inline scripts are
// untouched.
func addInlineScriptHashes(policy string, hashes []string) string {
	if len(hashes) == 0 {
		return policy
	}
	const marker = "script-src 'self'"
	if !strings.Contains(policy, marker) {
		return policy
	}
	var b strings.Builder
	b.WriteString(marker)
	for _, h := range hashes {
		b.WriteString(" '")
		b.WriteString(h)
		b.WriteString("'")
	}
	return strings.Replace(policy, marker, b.String(), 1)
}
