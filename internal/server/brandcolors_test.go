package server

import "testing"

func TestBrandColorInkPassesAA(t *testing.T) {
	for _, list := range [][]BrandColor{tagColors, drawerColors} {
		for _, c := range list {
			ink := inkFor(c.Hex)
			if r := contrastRatio(c.Hex, ink); r < 4.5 {
				t.Errorf("%s %s: ink %s only %.2f:1", c.Name, c.Hex, ink, r)
			}
		}
	}
}

func TestInkFor(t *testing.T) {
	cases := map[string]string{
		"#FFF3CF":      inkGraphite,
		"#D9D6CD":      inkGraphite,
		"#43464F":      inkPaper,
		"#3f4b60":      inkPaper,
		"#2A58B8":      inkPaper, // legacy colour from before the fixed list
		"#e2e8f0":      inkGraphite,
		"#fff":         inkGraphite,
		"":             inkGraphite,
		"hsl(1,2%,3%)": inkGraphite,
	}
	for in, want := range cases {
		if got := inkFor(in); got != want {
			t.Errorf("inkFor(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestIsTagColor(t *testing.T) {
	if !isTagColor("#d9d6cd") {
		t.Error("paper-3 in lower case should be a tag colour")
	}
	if isTagColor("#3b82f6") {
		t.Error("Tailwind blue should not be a tag colour")
	}
}
