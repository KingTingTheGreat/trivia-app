package util

import (
	"regexp"
	"strings"
)

// MAX_NAME_LEN is the most characters a player name (first and last name combined, spaces
// included) may have.
const MAX_NAME_LEN = 30

// NAME_RULE is shown to users when a player name is rejected. keep it in sync with validName
// and MAX_NAME_LEN.
const NAME_RULE = "name can only contain letters, numbers, spaces, -, and _ (max 30 characters)"

var validName = regexp.MustCompile(`^[a-zA-Z0-9 _-]{1,30}$`)

// HasInvalidChar reports whether s is not a valid player name: empty, longer than
// MAX_NAME_LEN, or containing anything other than ASCII letters, digits, spaces, '-' and '_'.
func HasInvalidChar(s string) bool {
	return !validName.MatchString(s)
}

func CleanName(s string) string {
	return strings.TrimSpace(strings.ToLower(s))
}
