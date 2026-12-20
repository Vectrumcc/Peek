package aiproxy

import "testing"

func TestCostCacheMultipliers(t *testing.T) {
	got := Cost(Price{Input: 3, Output: 15}, 1e6, 1e6, 1e6, 1e6)
	if d := got - 22.05; d > 1e-9 || d < -1e-9 {
		t.Fatalf("cost %v, want 22.05", got)
	}
	if Cost(Price{}, 5, 5, 5, 5) != 0 {
		t.Fatal("zero price must cost 0")
	}
}

func TestPricesCRUD(t *testing.T) {
	e := newEnv(t)
	if code, _, l := e.api("PUT", "/api/ai/prices/%20gpt-x%20", `{"input":1.5,"output":6}`); code != 200 {
		t.Fatalf("put %d %v", code, l)
	}
	if code, _, _ := e.api("PUT", "/api/ai/prices/gpt-x", `{"input":2,"output":8}`); code != 200 {
		t.Fatalf("overwrite %d", code)
	}
	code, _, l := e.api("GET", "/api/ai/prices", "")
	if code != 200 {
		t.Fatalf("list %d", code)
	}
	found := false
	for _, x := range l {
		m := x.(map[string]any)
		if m["model"] == "gpt-x" {
			found = true
			if m["input"] != 2.0 || m["output"] != 8.0 {
				t.Fatalf("row %v", m)
			}
		}
	}
	if !found {
		t.Fatalf("trimmed model missing: %v", l)
	}
	if code, _, _ := e.api("PUT", "/api/ai/prices/gpt-x", `{"input":-1,"output":0}`); code != 400 {
		t.Fatalf("negative: %d", code)
	}
	if code, _, _ := e.api("PUT", "/api/ai/prices/gpt-x", `{"input":1,"output":-0.5}`); code != 400 {
		t.Fatalf("negative output: %d", code)
	}
	if code, _, _ := e.api("PUT", "/api/ai/prices/%20%20", `{"input":1,"output":1}`); code != 400 {
		t.Fatalf("blank model: %d", code)
	}
	if code, _, _ := e.api("DELETE", "/api/ai/prices/gpt-x", ""); code != 204 {
		t.Fatalf("delete %d", code)
	}
	_, _, l = e.api("GET", "/api/ai/prices", "")
	for _, x := range l {
		if x.(map[string]any)["model"] == "gpt-x" {
			t.Fatal("not deleted")
		}
	}
}
