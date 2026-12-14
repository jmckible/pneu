package imgproxy

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/jmckible/pneu/web"
)

type vector struct {
	Host       string `json:"host"`
	Drop       bool   `json:"drop"`
	Redirector bool   `json:"redirector"`
}

type vectors struct {
	Shipped   []vector `json:"shipped"`
	Synthetic struct {
		Table json.RawMessage `json:"table"`
		Hosts []vector        `json:"hosts"`
	} `json:"synthetic"`
	Good []tableVector `json:"good"`
	Bad  []tableVector `json:"bad"`
}

type tableVector struct {
	Why   string          `json:"why"`
	Table json.RawMessage `json:"table"`
}

func shipped(t *testing.T) *Table {
	t.Helper()
	b, err := web.Static.ReadFile("static/trackers.js")
	if err != nil {
		t.Fatal(err)
	}
	tab, err := ParseTable(b)
	if err != nil {
		t.Fatal(err)
	}
	return tab
}

func frame(j []byte) []byte { return []byte(tableFirst + "\n" + string(j) + "\n;\n") }

// TestVectors holds the Go matcher to mailframe.js's: web/trackers.test.js
// reads the same file.
func TestVectors(t *testing.T) {
	b, err := os.ReadFile("../../testdata/trackers/vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var v vectors
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	check := func(tab *Table, vs []vector) {
		for _, x := range vs {
			if d, r := tab.Drop(x.Host), tab.Redirector(x.Host); d != x.Drop || r != x.Redirector {
				t.Errorf("%s: drop %v redirector %v, want %v %v", x.Host, d, r, x.Drop, x.Redirector)
			}
		}
	}
	if len(v.Shipped) < 20 || len(v.Synthetic.Hosts) < 10 || len(v.Good) < 5 || len(v.Bad) < 50 {
		t.Fatal("vectors file too short")
	}
	check(shipped(t), v.Shipped)
	syn, err := ParseTable(frame(v.Synthetic.Table))
	if err != nil {
		t.Fatal(err)
	}
	check(syn, v.Synthetic.Hosts)
	for _, good := range v.Good {
		if tab, err := ParseTable(frame(good.Table)); tab == nil || err != nil {
			t.Errorf("%s: refused", good.Why)
		}
	}
	for _, bad := range v.Bad {
		if tab, err := ParseTable(frame(bad.Table)); tab != nil || err == nil {
			t.Errorf("%s: accepted", bad.Why)
		}
	}
}

func TestTableFraming(t *testing.T) {
	good, err := web.Static.ReadFile("static/trackers.js")
	if err != nil {
		t.Fatal(err)
	}
	s := string(good)
	for why, src := range map[string]string{
		"first line":   strings.Replace(s, tableFirst, tableFirst+" ", 1),
		"last line":    strings.TrimSuffix(s, ";\n") + "};\n",
		"CR":           strings.ReplaceAll(s, "\n", "\r\n"),
		"two values":   strings.Replace(s, "\n;\n", "\n{}\n;\n", 1),
		"not JSON":     tableFirst + "\n{\"a\": 1,}\n;\n",
		"empty":        "",
		"no last line": tableFirst + "\n{}\n",
	} {
		if tab, err := ParseTable([]byte(src)); tab != nil || err == nil {
			t.Errorf("%s: accepted", why)
		}
	}
	// No trailing newline is the same file.
	if _, err := ParseTable([]byte(strings.TrimSuffix(s, "\n"))); err != nil {
		t.Error(err)
	}
	var nilTable *Table
	if nilTable.Drop("mltrk.io") || nilTable.Redirector("list-manage.com") {
		t.Error("nil table matched")
	}
}

// TestNonASCIIHosts: the matcher's domain is ASCII host names, all either
// caller passes. A host with any other byte matches nothing, rather than
// what Go's Unicode lowercasing makes of it (mailframe.js's differs).
func TestNonASCIIHosts(t *testing.T) {
	tab := shipped(t)
	for ascii, other := range map[string]string{
		"pixel.watch":     "pİxel.watch",     // İ: Go lowers it to i
		"mltrk.io":        "mltrK.io",        // the Kelvin sign: Go lowers it to k
		"MLTRK.IO":        "MLTRK.IO",        //
		"list-manage.com": "lİst-manage.com", // a redirector
	} {
		if !tab.Drop(ascii) && !tab.Redirector(ascii) {
			t.Errorf("%s: no match", ascii)
		}
		if tab.Drop(other) || tab.Redirector(other) {
			t.Errorf("%q matched", other)
		}
	}
	if h, ok := normHost("A.Example.COM.."); !ok || h != "a.example.com" {
		t.Errorf("normHost: %q %v", h, ok)
	}
}
