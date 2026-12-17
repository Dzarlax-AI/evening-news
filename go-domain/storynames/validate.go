package storynames

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	minName = 3
	maxName = 120
)

// valid cleans and checks a model answer. It never repairs content: a name
// that fails any rule is dropped and the story keeps its old title.
func valid(ru, sr string) (string, string, bool) {
	ru, sr = strings.TrimSpace(ru), strings.TrimSpace(sr)
	if !plain(ru) || !plain(sr) {
		return "", "", false
	}
	if !hasCyrillic(ru) || hasCyrillic(sr) {
		return "", "", false
	}
	return ru, sr, true
}

func plain(s string) bool {
	if n := utf8.RuneCountInString(s); n < minName || n > maxName || !utf8.ValidString(s) {
		return false
	}
	if strings.HasSuffix(s, ".") {
		return false
	}
	letters := 0
	for _, r := range s {
		if unicode.IsControl(r) || r == ' ' || r == ' ' {
			return false
		}
		if unicode.IsLetter(r) {
			letters++
		}
	}
	return letters >= 2
}

func hasCyrillic(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Cyrillic, r) {
			return true
		}
	}
	return false
}
