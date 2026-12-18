package web

import (
	"regexp"
	"strings"
	"testing"

	assets "github.com/jmckible/pneu/web"
)

// The card's rules and the list's compose button (app.css, every rule
// whose selector names main.card or #write) keep the phone's CSS rules
// (docs/agents/phone.md): no !important; colours from the theme's
// tokens, never a literal; text sizes from the type tokens alone; and a
// field the keyboard types into is never under 16px, or iOS zooms the
// page to it. The list's foot clears the button: #panes keeps the room
// the floating controls take.
func TestCardCSS(t *testing.T) {
	b, err := assets.Static.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	rules, err := cssRules(string(b))
	if err != nil {
		t.Fatal(err)
	}
	colourProp := regexp.MustCompile(`^(color|background|background-color|border(-(top|right|bottom|left))?(-color)?|outline(-color)?|box-shadow|caret-color|fill|stroke|text-decoration-color|accent-color)$`)
	literal := regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b|\b(rgba?|hsla?|hwb|lab|lch|oklab|oklch|color)\(|\b(white|black|red|green|blue|gray|grey|silver|orange|yellow)\b`)
	typeToken := regexp.MustCompile(`^var\(--t-[a-z0-9]+\)$`)
	typing := regexp.MustCompile(`\b(input|textarea|select)\b`)
	tokens := regexp.MustCompile(`var\(--[a-z0-9-]+\)`)
	n, fields, panes := 0, 0, false
	for _, r := range rules {
		if !strings.Contains(r.sel, "main.card") && !strings.Contains(r.sel, "#write") {
			continue
		}
		n++
		if !strings.HasPrefix(r.sel, "body[data-phone]") && !strings.HasPrefix(r.sel, ":root[data-phone]") {
			t.Errorf("%q isn't the phone's", r.sel)
		}
		for _, d := range r.decls {
			k, v := d[0], d[1]
			if strings.Contains(v, "!important") || strings.Contains(k, "!important") {
				t.Errorf("%q %s: !important", r.sel, k)
			}
			if colourProp.MatchString(k) && literal.MatchString(tokens.ReplaceAllString(v, "")) {
				t.Errorf("%q %s: %q is a literal colour", r.sel, k, v)
			}
			size := ""
			switch k {
			case "font-size":
				size = v
			case "font":
				size, _, _ = strings.Cut(v, "/")
				if !strings.Contains(v, "/") {
					size, _, _ = strings.Cut(v, " ")
				}
			}
			if size == "" || size == "inherit" {
				continue
			}
			if typing.MatchString(r.sel) {
				fields++
				if !strings.HasPrefix(size, "max(16px, var(--t-") {
					t.Errorf("%q %s: %q may be under 16px in a typing field", r.sel, k, v)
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
	if n < 40 || fields == 0 {
		t.Fatalf("%d rules, %d typing fields' sizes: the selectors moved", n, fields)
	}
	if !panes {
		t.Error("the list's foot doesn't clear the compose button")
	}
}
