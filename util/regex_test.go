package util

import (
	"strings"
	"testing"
)

func TestHasInvalidChar(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want bool
	}{
		{"letters", "alice", false},
		{"mixed case and digits", "Alice123", false},
		{"digits only", "12345", false},
		{"single char", "a", false},
		{"underscore", "a_b", false},
		{"dash", "a-b", false},
		{"space inside", "Mary Ann", false},
		{"all allowed kinds", "Team-7_b Z", false},
		{"unicode letters", "héllo", true},
		{"emoji", "bob😀", true},
		{"hash", "a#b", true},
		{"percent", "a%b", true},
		{"ampersand", "a&b", true},
		{"equals", "a=b", true},
		{"quote", "a'b", true},
		{"backslash", `a\b`, true},
		// these used to be accepted; they break html, urls or the websocket handshake
		{"less than", "a<b", true},
		{"slash", "a/b", true},
		{"at", "a@b", true},
		{"dot", "a.b", true},
		{"plus", "a+b", true},
		{"parens", "a(b)", true},
		{"markup", "<b>x</b>", true},
		{"path traversal", "../x", true},
		{"newline", "a\nb", true},
		{"tab", "a\tb", true},
		{"empty", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := HasInvalidChar(tt.in); got != tt.want {
				t.Errorf("HasInvalidChar(%q) = %v, want %v", tt.in, got, tt.want)
			}
		})
	}
}

func TestNameRuleMentionsEveryAllowedKind(t *testing.T) {
	for _, want := range []string{"letters", "numbers", "spaces", "-", "_"} {
		if !strings.Contains(NAME_RULE, want) {
			t.Errorf("NAME_RULE %q does not mention %q", NAME_RULE, want)
		}
	}
}

func TestCleanName(t *testing.T) {
	tests := []struct{ in, want string }{
		{"Alice", "alice"},
		{"  Bob  ", "bob"},
		{"CAROL", "carol"},
		{"\tDave\n", "dave"},
		{"already", "already"},
		{"", ""},
		{"   ", ""},
		{"Mixed Case Name", "mixed case name"},
	}
	for _, tt := range tests {
		if got := CleanName(tt.in); got != tt.want {
			t.Errorf("CleanName(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}
