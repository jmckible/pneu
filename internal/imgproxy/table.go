package imgproxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"unicode/utf16"
)

// Table is trackers.js compiled: the drop hosts and redirectors the URL
// contract refuses. Its checks and matching are mailframe.js's
// (checkTrackers), held to the same answers by the vectors in
// testdata/trackers/vectors.json, which web/trackers.test.js reads too.
// The link rules (strip, unwrap) are checked as mailframe.js checks them,
// so the two accept the same tables, and otherwise unused: cleaning a link
// is the frame's.
type Table struct {
	pixels []pixelRule
	redirs []*regexp.Regexp
	ok     bool // ParseTable made it: New refuses any other
}

type pixelRule struct {
	re   *regexp.Regexp
	len  int
	drop bool
}

const tableFirst = "Pneu.trackers ="

var (
	errTable = errors.New("imgproxy: trackers.js is not a valid table")

	// mailframe.js's TRACKER_HOST without its lookaheads (RE2 has none):
	// the length and the one '#' are checked beside it.
	trackerHost = regexp.MustCompile(`^(?:[a-z0-9#](?:[a-z0-9#-]{0,61}[a-z0-9#])?\.)+[a-z]{2,63}$`)
	trackerName = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9 .&'+-]{0,38}[A-Za-z0-9.])?$`)
	// mailframe.js's TRACKER_PARAM, TRACKER_STRIP and TRACKER_AFTER.
	trackerParam = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]{0,39}$`)
	trackerStrip = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]{0,39}\*?$`)
	trackerAfter = regexp.MustCompile(`^/(?:[A-Za-z0-9_~-][A-Za-z0-9_.~-]{0,62}/){1,8}$`)
	limits       = map[string]int{"pixels": 512, "redirectors": 256, "strip": 64, "unwrap": 64}
)

const maxSources = 2000

// ParseTable reads trackers.js's bytes: first line exactly
// "Pneu.trackers =", last ";", strict JSON between, and the table
// checkTrackers accepts. Anything else is no table, and a Fetcher without
// one refuses every URL.
func ParseTable(src []byte) (*Table, error) {
	if bytes.ContainsRune(src, '\r') {
		return nil, errTable
	}
	lines := bytes.Split(bytes.TrimSuffix(src, []byte("\n")), []byte("\n"))
	if len(lines) < 3 || string(lines[0]) != tableFirst || string(lines[len(lines)-1]) != ";" {
		return nil, errTable
	}
	var v any
	if err := json.Unmarshal(bytes.Join(lines[1:len(lines)-1], []byte("\n")), &v); err != nil {
		return nil, errTable
	}
	return compile(v)
}

func compile(v any) (*Table, error) {
	t, ok := v.(map[string]any)
	if !ok || !onlyKeys(t, "sources", "pixels", "redirectors", "strip", "unwrap") || len(t) != 5 {
		return nil, errTable
	}
	src, ok := t["sources"].(string)
	if !ok || src == "" || len(utf16.Encode([]rune(src))) > maxSources {
		return nil, errTable
	}
	lists := map[string][]any{}
	for k, lim := range limits {
		l, ok := t[k].([]any)
		if !ok || len(l) > lim {
			return nil, errTable
		}
		lists[k] = l
	}
	tab := &Table{}
	seen := map[string]bool{}
	drops := false
	for _, e := range lists["pixels"] {
		p, ok := e.(map[string]any)
		if !ok || !onlyKeys(p, "host", "name", "drop") {
			return nil, errTable
		}
		if name, ok := p["name"].(string); !ok || !trackerName.MatchString(name) {
			return nil, errTable
		}
		drop := false
		if d, in := p["drop"]; in {
			if d != true {
				return nil, errTable
			}
			drop = true
		}
		host, _ := p["host"].(string)
		re, ok := hostRule(p["host"], seen)
		if !ok {
			return nil, errTable
		}
		tab.pixels = append(tab.pixels, pixelRule{re: re, len: len(host), drop: drop})
		drops = drops || drop
	}
	seen = map[string]bool{}
	for _, h := range lists["redirectors"] {
		re, ok := hostRule(h, seen)
		if !ok {
			return nil, errTable
		}
		tab.redirs = append(tab.redirs, re)
	}
	// An emptied table must not pass for one: it would let every pixel through.
	if !drops || len(tab.redirs) == 0 {
		return nil, errTable
	}
	seen = map[string]bool{}
	for _, e := range lists["strip"] {
		s, ok := e.(string)
		if !ok || !trackerStrip.MatchString(s) || seen[s] {
			return nil, errTable
		}
		seen[s] = true
	}
	seen = map[string]bool{}
	for _, e := range lists["unwrap"] {
		if !unwrapRule(e, seen) {
			return nil, errTable
		}
	}
	tab.ok = true
	return tab, nil
}

// unwrapRule checks one unwrap entry: exactly host and one of param (a
// parameter name) or after (a fixed path prefix), the host as a pixel's.
func unwrapRule(e any, seen map[string]bool) bool {
	u, ok := e.(map[string]any)
	if !ok || !onlyKeys(u, "host", "param", "after") || len(u) != 2 {
		return false
	}
	if p, in := u["param"]; in {
		if s, ok := p.(string); !ok || !trackerParam.MatchString(s) {
			return false
		}
	} else if a, in := u["after"]; in {
		if s, ok := a.(string); !ok || !trackerAfter.MatchString(s) {
			return false
		}
	} else {
		return false
	}
	_, ok = hostRule(u["host"], seen)
	return ok
}

func onlyKeys(m map[string]any, keys ...string) bool {
	for k := range m {
		ok := false
		for _, want := range keys {
			ok = ok || k == want
		}
		if !ok {
			return false
		}
	}
	return true
}

func hostRule(v any, seen map[string]bool) (*regexp.Regexp, bool) {
	h, ok := v.(string)
	if !ok || len(h) < 4 || len(h) > 253 || strings.Count(h, "#") > 1 || !trackerHost.MatchString(h) || seen[h] {
		return nil, false
	}
	for _, l := range strings.Split(h, ".") {
		if l == "#" { // could match an empty label
			return nil, false
		}
	}
	seen[h] = true
	return regexp.MustCompile(`(?:^|\.)` + strings.Replace(regexp.QuoteMeta(h), "#", "[0-9]*", 1) + `$`), true
}

// normHost lowercases an ASCII host name and drops its trailing dots. A
// host with any byte past ASCII is no host name, and the table names
// none: Unicode case mappings differ between Go and JavaScript.
func normHost(h string) (string, bool) {
	b := []byte(h)
	for i, c := range b {
		switch {
		case c >= 0x80:
			return "", false
		case 'A' <= c && c <= 'Z':
			b[i] = c + 'a' - 'A'
		}
	}
	return strings.TrimRight(string(b), "."), true
}

// Drop reports whether the longest pixel entry matching host (of two as
// long, a drop entry) is a drop entry: a host that serves nothing but
// pixels.
func (t *Table) Drop(host string) bool {
	h, ok := normHost(host)
	if t == nil || !ok {
		return false
	}
	var best *pixelRule
	for i := range t.pixels {
		p := &t.pixels[i]
		if !p.re.MatchString(h) {
			continue
		}
		if best == nil || p.len > best.len || (p.len == best.len && p.drop && !best.drop) {
			best = p
		}
	}
	return best != nil && best.drop
}

// Redirector reports whether a redirector entry matches host.
func (t *Table) Redirector(host string) bool {
	h, ok := normHost(host)
	if t == nil || !ok {
		return false
	}
	for _, re := range t.redirs {
		if re.MatchString(h) {
			return true
		}
	}
	return false
}
