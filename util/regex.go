package util

import (
	"regexp"
	"strings"
)

// NAME_RULE is shown to users when a player name is rejected. keep it in sync with validName.
const NAME_RULE = "name can only contain letters, numbers, spaces, -, and _"

var validName = regexp.MustCompile(`^[a-zA-Z0-9 _-]+$`)

// HasInvalidChar reports whether s is not a valid player name: empty, or containing
// anything other than ASCII letters, digits, spaces, '-' and '_'.
func HasInvalidChar(s string) bool {
	return !validName.MatchString(s)
}

func CleanName(s string) string {
	return strings.TrimSpace(strings.ToLower(s))
}
