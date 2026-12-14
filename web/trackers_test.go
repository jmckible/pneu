package web

import (
	"bytes"
	"encoding/json"
	"testing"
)

// TestTrackersFraming holds static/trackers.js to the framing the browser,
// node and (later) the prefetcher all rely on (docs/trackers.md):
// first line exactly "Pneu.trackers =", last line ";", strict JSON between,
// with the table's keys.
func TestTrackersFraming(t *testing.T) {
	b, err := Static.ReadFile("static/trackers.js")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.ContainsRune(b, '\r') {
		t.Fatal("CR in trackers.js")
	}
	lines := bytes.Split(bytes.TrimSuffix(b, []byte("\n")), []byte("\n"))
	if len(lines) < 3 || string(lines[0]) != "Pneu.trackers =" || string(lines[len(lines)-1]) != ";" {
		t.Fatalf("framing: first %q, last %q", lines[0], lines[len(lines)-1])
	}
	body := bytes.Join(lines[1:len(lines)-1], []byte("\n"))
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	var table struct {
		Sources string `json:"sources"`
		Pixels  []struct {
			Host string `json:"host"`
			Name string `json:"name"`
			Drop *bool  `json:"drop"`
		} `json:"pixels"`
		Redirectors []string `json:"redirectors"`
		Strip       []string `json:"strip"`
		Unwrap      []struct {
			Host  string  `json:"host"`
			Param *string `json:"param"`
			After *string `json:"after"`
		} `json:"unwrap"`
	}
	if err := dec.Decode(&table); err != nil {
		t.Fatal(err)
	}
	if dec.More() {
		t.Fatal("more than one JSON value")
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(body, &keys); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"sources", "pixels", "redirectors", "strip", "unwrap"} {
		if v, ok := keys[k]; !ok || string(v) == "null" {
			t.Errorf("no %s", k)
		}
	}
	if table.Sources == "" || len(table.Pixels) == 0 || len(table.Redirectors) == 0 || table.Strip == nil || table.Unwrap == nil {
		t.Errorf("empty table: %+v", table)
	}
	drops := 0
	for _, p := range table.Pixels {
		if p.Host == "" || p.Name == "" || (p.Drop != nil && !*p.Drop) {
			t.Errorf("bad pixel entry %+v", p)
		}
		if p.Drop != nil {
			drops++
		}
	}
	// mailframe.js refuses a table that drops nothing, so would the page.
	if drops == 0 {
		t.Error("no drop entry in pixels")
	}
	for _, u := range table.Unwrap {
		if u.Host == "" || (u.Param == nil) == (u.After == nil) {
			t.Errorf("bad unwrap entry %+v", u)
		}
	}
}
