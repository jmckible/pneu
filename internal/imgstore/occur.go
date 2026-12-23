package imgstore

import (
	"html"
	"strings"
)

// decodeOnce is content with its character references decoded once, as
// the parser decodes an attribute's (a <style>'s text reaches the page
// undecoded, so the raw content counts too).
func decodeOnce(content string) string {
	if !strings.Contains(content, "&") {
		return content
	}
	return html.UnescapeString(content)
}

// occurs reports whether u occurs whole in text: preceded by the start,
// whitespace or one of "'( and followed by the end, whitespace or one of
// "'). The rule bounds the caller, not the sender: what it lets through
// the sender could have written as an image. Linear in len(text)+len(u),
// however the two overlap (KMP), so a message can't make it quadratic.
func occurs(text, u string) bool {
	ok, _ := occursSteps(text, u)
	return ok
}

// occursSteps is occurs, and how many times its loops went round: a
// count, so a test needn't time them.
func occursSteps(text, u string) (ok bool, steps int) {
	if u == "" || !strings.Contains(text, u) {
		return false, 0
	}
	fail := make([]int, len(u))
	for i, k := 1, 0; i < len(u); i++ {
		steps++
		for k > 0 && u[i] != u[k] {
			steps++
			k = fail[k-1]
		}
		if u[i] == u[k] {
			k++
		}
		fail[i] = k
	}
	for i, k := 0, 0; i < len(text); i++ {
		steps++
		for k > 0 && text[i] != u[k] {
			steps++
			k = fail[k-1]
		}
		if text[i] == u[k] {
			k++
		}
		if k == len(u) {
			at, end := i+1-len(u), i+1
			if (at == 0 || opens(text[at-1])) && (end == len(text) || closes(text[end])) {
				return true, steps
			}
			k = fail[k-1]
		}
	}
	return false, steps
}

func space(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\f' || c == '\r' }
func opens(c byte) bool { return space(c) || c == '"' || c == '\'' || c == '(' }
func closes(c byte) bool {
	return space(c) || c == '"' || c == '\'' || c == ')'
}
