package version

import "testing"

func TestCompare(t *testing.T) {
	cases := []struct {
		a, b string
		cmp  int
		ok   bool
	}{
		{"v0.1.0", "v0.2.0", -1, true},
		{"v0.2.0", "v0.1.9", 1, true},
		{"v1.0.0", "v0.9.9", 1, true},
		{"v0.10.0", "v0.9.0", 1, true}, // numeric, not string, order
		{"v0.2.0", "v0.2.0", 0, true},
		{"v0.2.0-dirty", "v0.2.0", 0, true},
		{"v0.1.0-16-gdaef461", "v0.1.0", 1, true},
		{"v0.1.0-16-gdaef461", "v0.1.0-20-gabc1234", -1, true},
		{"v0.1.0-16-gdaef461-dirty", "v0.1.0-16-g1111111", 0, true},
		{"v0.1.0-16-gdaef461", "v0.2.0", -1, true},
		{"v0.2.0-rc1", "v0.2.0", -1, true},
		{"0.2.0", "v0.2.0", 0, true},
		{"dev", "v0.2.0", 0, false},
		{"v0.2.0", "dev", 0, false},
		{"daef461", "v0.2.0", 0, false},
		{"", "v0.2.0", 0, false},
		{"v0.2", "v0.2.0", 0, false},
	}
	for _, c := range cases {
		cmp, ok := Compare(c.a, c.b)
		if cmp != c.cmp || ok != c.ok {
			t.Errorf("Compare(%q, %q) = %d, %v; want %d, %v", c.a, c.b, cmp, ok, c.cmp, c.ok)
		}
	}
}

func TestOlder(t *testing.T) {
	if !Older("v0.1.0", "v0.2.0") || Older("v0.2.0", "v0.2.0") || Older("dev", "v0.2.0") || Older("v0.1.0", "dev") {
		t.Fatal("Older wrong")
	}
}
