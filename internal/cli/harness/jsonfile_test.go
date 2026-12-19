package harness

import (
	"testing"
)

func TestJSONDocSetLayouts(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"empty object", "{}", "{\n  \"a\": {\n    \"b\": 1\n  }\n}"},
		{"empty file", "", "{\n  \"a\": {\n    \"b\": 1\n  }\n}\n"},
		{"tabs", "{\n\t\"x\": true\n}", "{\n\t\"x\": true,\n\t\"a\": {\n\t\t\"b\": 1\n\t}\n}"},
		{"trailing line comment", "{\n  \"x\": 1 // keep\n}", "{\n  \"x\": 1, // keep\n  \"a\": {\n    \"b\": 1\n  }\n}"},
		{"trailing comma", "{\n  \"x\": 1,\n}", "{\n  \"x\": 1,\n  \"a\": {\n    \"b\": 1\n  }\n}"},
		{"existing parent", "{\n  \"a\": {\n    \"c\": 2\n  }\n}", "{\n  \"a\": {\n    \"c\": 2,\n    \"b\": 1\n  }\n}"},
		{"replace keeps comment", "{\n  \"a\": {\n    // why\n    \"b\": 0\n  }\n}", "{\n  \"a\": {\n    // why\n    \"b\": 1\n  }\n}"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d, err := parseJSONDoc([]byte(c.in))
			if err != nil {
				t.Fatal(err)
			}
			if err := d.set([]string{"a", "b"}, 1); err != nil {
				t.Fatal(err)
			}
			got := string(d.bytes())
			if got != c.want {
				t.Fatalf("got\n%s\nwant\n%s", got, c.want)
			}
			mustJSONC(t, []byte(got))
		})
	}
}

func TestJSONDocEscapesPointer(t *testing.T) {
	d, _ := parseJSONDoc([]byte(`{"a/b": {"c~d": "x"}}`))
	if got := d.getString("a/b", "c~d"); got != "x" {
		t.Fatalf("getString = %q", got)
	}
	if err := d.remove("a/b", "c~d"); err != nil {
		t.Fatal(err)
	}
	if err := d.remove("missing", "path"); err != nil {
		t.Fatal(err)
	}
	if got := string(d.bytes()); got != `{"a/b": {}}` {
		t.Fatalf("got %s", got)
	}
}

func TestJSONDocRejectsNonObjects(t *testing.T) {
	if _, err := parseJSONDoc([]byte(`[1]`)); err == nil {
		t.Fatal("array root accepted")
	}
	d, _ := parseJSONDoc([]byte(`{"env": "oops"}`))
	if err := d.set([]string{"env", "X"}, "y"); err == nil {
		t.Fatal("set through a string accepted")
	}
}
