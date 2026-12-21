package jsonopt

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"testing"
)

func TestStrict(t *testing.T) {
	type in struct {
		X string   `json:"x"`
		Y []string `json:"y"`
	}
	type doc struct {
		A string         `json:"a"`
		N uint64         `json:"n"`
		B bool           `json:"b"`
		O *in            `json:"o"`
		M map[string]int `json:"m"`
		R jsontext.Value `json:"r"`
	}
	var d doc
	if err := json.Unmarshal([]byte(` {"a":"hi","n":3,"b":true,"o":{"x":"q","y":["a"]},"m":{"k":1},"r":null} `), &d, Strict); err != nil {
		t.Fatal(err)
	}
	if d.A != "hi" || d.N != 3 || !d.B || d.O.X != "q" || d.M["k"] != 1 || string(d.R) != "null" {
		t.Fatalf("%+v", d)
	}
	for _, bad := range []string{
		``, `null`, `[]`, `{"a":"hi"`, `{"a":"hi"}{}`, `{"a":"hi"} x`,
		`{"a":"hi","a":"ho"}`, `{"A":"hi"}`, `{"z":1}`, `{"a":1}`, `{"a":null}`,
		`{"n":-1}`, `{"n":1.5}`, `{"n":1e3}`, `{"n":"5"}`, `{"n":01}`, `{"n":-0}`, `{"n":null}`,
		`{"n":99999999999999999999999}`, `{"b":"true"}`, `{"b":null}`,
		`{"o":null}`, `{"o":{"x":1,"x":2}}`, `{"o":{"q":1}}`, `{"o":[]}`, `{"o":{"y":[null]}}`,
		`{"m":{"k":null}}`, `{"m":{"k":1,"k":2}}`, `{"r":{"z":1,"z":2}}`,
		"{\"a\":\"\xff\"}", `{"a":"\ud800"}`,
	} {
		var d doc
		if err := json.Unmarshal([]byte(bad), &d, Strict); err == nil {
			t.Errorf("Strict accepted %s", bad)
		}
	}
}

func TestNoNullSkips(t *testing.T) {
	var d struct {
		A string `json:"a"`
	}
	if err := json.Unmarshal([]byte(`{"a":"x","z":{"q":null}}`), &d, NoNull); err != nil || d.A != "x" {
		t.Fatal(d, err)
	}
	for _, bad := range []string{`{"a":null}`, `{"a":"x","z":{"q":1,"q":2}}`} {
		if err := json.Unmarshal([]byte(bad), &d, NoNull); err == nil {
			t.Errorf("NoNull accepted %s", bad)
		}
	}
}

func TestArrayObject(t *testing.T) {
	type e struct {
		A string `json:"a"`
	}
	got, err := Array[e]([]byte(` [{"a":"x"},{"a":"y"}] `), 2, Strict)
	if err != nil || len(got) != 2 || got[1].A != "y" {
		t.Fatal(got, err)
	}
	if got, err := Array[e]([]byte(`[]`), 0, Strict); err != nil || got == nil {
		t.Fatal(got, err)
	}
	if _, err := Array[e]([]byte(`[{"a":"x"},{"a":"y"},{"a":`), 2, Strict); err != ErrOver {
		t.Fatalf("over the cap: %v", err)
	}
	m, err := Object[e]([]byte(`{"k":{"a":"x"}}`), 1, Strict)
	if err != nil || m["k"].A != "x" {
		t.Fatal(m, err)
	}
	if _, err := Object[e]([]byte(`{"k":{"a":"x"},"l":{}}`), 1, Strict); err != ErrOver {
		t.Fatalf("over the cap: %v", err)
	}
	for _, bad := range []string{``, `null`, `{}`, `[null]`, `[{"b":1}]`, `[{"a":"x"}] []`, `[{"a":"x"}`} {
		if _, err := Array[e]([]byte(bad), 9, Strict); err == nil {
			t.Errorf("Array took %s", bad)
		}
	}
	for _, bad := range []string{`[]`, `null`, `{"k":null}`, `{"k":{},"k":{}}`, `{"k":{"a":1}}`} {
		if _, err := Object[e]([]byte(bad), 9, Strict); err == nil {
			t.Errorf("Object took %s", bad)
		}
	}
}
