package ios

import "unicode/utf8"

// clip returns s cut to at most max bytes, with "…" after it when it was
// longer, and never inside a character: what the phone says, and what the
// agent reads of it, is not all ASCII.
func clip(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return wholeChars(s, max) + "…"
}

// wholeChars returns the first n bytes of s, which is longer, less the part
// of a character they end in.
func wholeChars(s string, n int) string {
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
