package jsonnorm

import "testing"

func TestEqualTextIgnoresOrderFormattingAndNumberSpelling(t *testing.T) {
	cases := []struct {
		a, b  string
		equal bool
	}{
		{`{"a":1,"b":{"c":[1,2]}}`, "{\n  \"b\": {\"c\": [1, 2.0]},\n  \"a\": 1e0\n}", true},
		{``, `{}`, true},
		{`{"a":1}`, `{"a":"1"}`, false},
		{`{"a":[1,2]}`, `{"a":[2,1]}`, false},
		{`{"a":0.5}`, `{"a":5e-1}`, true},
		{`{"a":null}`, `{}`, false},
	}
	for _, tc := range cases {
		if got := EqualText(tc.a, tc.b); got != tc.equal {
			t.Errorf("EqualText(%s, %s) = %v, want %v", tc.a, tc.b, got, tc.equal)
		}
	}
}

func TestObjectRejectsNonObjects(t *testing.T) {
	if _, err := Object(`[1]`); err == nil {
		t.Fatal("expected an error for an array")
	}
	if _, err := Object(`{"a":`); err == nil {
		t.Fatal("expected an error for broken JSON")
	}
}

func TestCanonicalKeepsLargeIntegersExact(t *testing.T) {
	got, err := Canonical(map[string]any{"id": 9007199254740993})
	if err != nil || got != `{"id":9007199254740993}` {
		t.Fatalf("got %s, %v", got, err)
	}
}
