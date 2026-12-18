package web

import (
	"os"
	"regexp"
	"strings"
	"testing"

	assets "github.com/jmckible/pneu/web"
)

// The phone's rules in the two sheets the card's page links beside its
// tokens (app.css and phone-sheets.css: every rule whose selector names
// data-phone) keep the phone's CSS rules (docs/agents/phone.md): no
// !important; colours from the theme's tokens, never a literal; text
// sizes from the type tokens alone; and a field the keyboard types into
// is never under 16px, or iOS zooms the page to it. A rule may reach a
// typing field by its tag or by the field's own id or name, and every
// typing field of the card is given its size by some rule. The card's and
// the list button's rules are under the phone's own selectors, and the
// list's foot clears the button: #panes keeps the room the floating
// controls take.
func TestCardCSS(t *testing.T) {
	var rules []cssRule
	for _, f := range []string{"static/app.css", "static/phone-sheets.css"} {
		b, err := assets.Static.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		r, err := cssRules(string(b))
		if err != nil {
			t.Fatal(err)
		}
		rules = append(rules, r...)
	}
	// The card's typing fields, as its template draws them: tag, id, name.
	tpl, err := os.ReadFile("templates/compose.html")
	if err != nil {
		t.Fatal(err)
	}
	_, card, _ := strings.Cut(string(tpl), `{{define "card"}}`)
	card, _, _ = strings.Cut(card, "</main>")
	type field struct{ tag, id, name string }
	var fields []field
	attr := func(tag, a string) string {
		m := regexp.MustCompile(`\b` + a + `="([^"]*)"`).FindStringSubmatch(tag)
		if m == nil {
			return ""
		}
		return m[1]
	}
	for _, m := range regexp.MustCompile(`<(input|textarea|select)\b[^>]*>`).FindAllStringSubmatch(card, -1) {
		if typ := attr(m[0], "type"); typ == "hidden" || typ == "file" {
			continue
		}
		fields = append(fields, field{m[1], attr(m[0], "id"), attr(m[0], "name")})
	}
	if len(fields) != 6 {
		t.Fatalf("the card's typing fields: %v", fields)
	}
	// reaches: a rule's selector may select f, by its tag as a word, its
	// id or its name.
	reaches := func(sel string, f field) bool {
		return regexp.MustCompile(`(^|[^-.#\w])`+f.tag+`\b`).MatchString(sel) ||
			f.id != "" && strings.Contains(sel, "#"+f.id) || f.name != "" && regexp.MustCompile(`\[name=["']?`+f.name+`\b`).MatchString(sel)
	}
	// The scrims behind a sheet are iOS's dimming, black at any theme:
	// the one literal colour the phone's sheets keep.
	scrim := map[string]bool{
		":where(body[data-phone]) dialog#attn::backdrop": true,
		"body[data-phone] dialog.sheet::backdrop":        true,
	}
	colourProp := regexp.MustCompile(`^(color|background|background-color|border(-(top|right|bottom|left))?(-color)?|outline(-color)?|box-shadow|caret-color|fill|stroke|text-decoration-color|accent-color)$`)
	literal := regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b|\b(rgba?|hsla?|hwb|lab|lch|oklab|oklch|color)\(|\b(white|black|red|green|blue|gray|grey|silver|orange|yellow)\b`)
	typeToken := regexp.MustCompile(`^var\(--t-[a-z0-9]+\)$`)
	fieldSize := regexp.MustCompile(`^max\(16px, var\(--t-[a-z0-9]+\)\)`)
	tokens := regexp.MustCompile(`var\(--[a-z0-9-]+\)`)
	n, cards, panes := 0, 0, false
	sized := map[field]bool{}
	for _, r := range rules {
		if !strings.Contains(r.sel, "data-phone") {
			continue
		}
		n++
		if strings.Contains(r.sel, "main.card") || strings.Contains(r.sel, "#write") {
			cards++
			if !strings.HasPrefix(r.sel, "body[data-phone]") && !strings.HasPrefix(r.sel, ":root[data-phone]") {
				t.Errorf("%q isn't the phone's", r.sel)
			}
		}
		var typing []field
		for _, f := range fields {
			if reaches(r.sel, f) {
				typing = append(typing, f)
			}
		}
		for _, d := range r.decls {
			k, v := d[0], d[1]
			if strings.Contains(v, "!important") || strings.Contains(k, "!important") {
				t.Errorf("%q %s: !important", r.sel, k)
			}
			if colourProp.MatchString(k) && !scrim[r.sel] && literal.MatchString(tokens.ReplaceAllString(v, "")) {
				t.Errorf("%q %s: %q is a literal colour", r.sel, k, v)
			}
			size := ""
			switch k {
			case "font-size":
				size = v
			case "font":
				// The size is the value up to its line height, or its
				// family; a max() keeps its own spaces.
				if m := fieldSize.FindString(v); m != "" {
					size = m
				} else if size, _, _ = strings.Cut(v, "/"); !strings.Contains(v, "/") {
					size, _, _ = strings.Cut(v, " ")
				}
			}
			if size == "" || size == "inherit" {
				continue
			}
			if len(typing) > 0 {
				if !fieldSize.MatchString(size) {
					t.Errorf("%q %s: %q may be under 16px in a typing field", r.sel, k, v)
				}
				for _, f := range typing {
					sized[f] = true
				}
				continue
			}
			if !typeToken.MatchString(size) {
				t.Errorf("%q %s: %q isn't a type token", r.sel, k, v)
			}
		}
		if r.sel == "body[data-phone]:has(#write) #panes" && r.last("padding-bottom") == "calc(var(--float) + var(--write) + 16px)" {
			panes = true
		}
	}
	for _, f := range fields {
		if !sized[f] {
			t.Errorf("the card's %s %q has no phone rule giving its size", f.tag, f.name)
		}
	}
	if n < 200 || cards < 40 {
		t.Fatalf("%d phone rules, %d the card's: the selectors moved", n, cards)
	}
	if !panes {
		t.Error("the list's foot doesn't clear the compose button")
	}
}
