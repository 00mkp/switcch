package hooks

import "strings"

const wrapMarker = " statusline --wrap "

// shq single-quotes s for sh (the result is one word, whatever s contains).
func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// shUnquote reverses shq-style quoting: a run of '…' segments and \x escapes
// making up exactly one word. ok=false for anything else.
func shUnquote(s string) (string, bool) {
	var b strings.Builder
	for i := 0; i < len(s); {
		switch s[i] {
		case '\'':
			j := strings.IndexByte(s[i+1:], '\'')
			if j < 0 {
				return "", false
			}
			b.WriteString(s[i+1 : i+1+j])
			i += j + 2
		case '\\':
			if i+1 >= len(s) {
				return "", false
			}
			b.WriteByte(s[i+1])
			i += 2
		default:
			return "", false
		}
	}
	return b.String(), true
}

// WrapStatusLine is the status-line command that runs cmd through switcch,
// which prefixes the chat's account.
func WrapStatusLine(cmd, exe string) string { return shq(exe) + wrapMarker + shq(cmd) }

// UnwrapStatusLine returns the original command of a switcch wrap.
func UnwrapStatusLine(cmd string) (string, bool) {
	head, rest, ok := strings.Cut(cmd, wrapMarker)
	if !ok || !strings.Contains(head, "switcch") {
		return "", false
	}
	return shUnquote(rest)
}
