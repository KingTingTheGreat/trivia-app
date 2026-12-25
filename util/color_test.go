package util

import (
	"slices"
	"strings"
	"testing"
)

func TestRandomTwColor(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 2000; i++ {
		c := RandomTwColor()
		if !slices.Contains(colors, c) {
			t.Fatalf("RandomTwColor() = %q, which is not in the palette", c)
		}
		if !strings.HasPrefix(c, "bg-") {
			t.Fatalf("color %q is not a tailwind background class", c)
		}
		seen[c] = true
	}
	// 2000 draws from 7 colors: missing one has probability ~7*(6/7)^2000 ≈ 0
	if len(seen) != len(colors) {
		t.Errorf("saw %d distinct colors in 2000 draws, want all %d", len(seen), len(colors))
	}
}

func TestColorsAreUnique(t *testing.T) {
	seen := map[string]bool{}
	for _, c := range colors {
		if seen[c] {
			t.Errorf("duplicate color %q in palette", c)
		}
		seen[c] = true
	}
}
