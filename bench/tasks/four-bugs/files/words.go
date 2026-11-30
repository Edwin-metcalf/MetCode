package fixture

import "strings"

// WordCount returns how many words are in s. Words are separated by any amount of whitespace.
func WordCount(s string) int {
	if s == "" {
		return 0
	}
	return len(strings.Split(s, " "))
}
