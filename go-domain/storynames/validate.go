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
// that fails any rule is dropped and the story keeps its old title. The third
// result names the failed rule for the pass log, empty when the answer is valid.
func valid(ru, sr string) (string, string, string) {
	ru, sr = strings.TrimSpace(ru), strings.TrimSpace(sr)
	switch {
	case !plain(ru):
		return "", "", "ru_shape"
	case !plain(sr):
		return "", "", "sr_shape"
	case hasCyrillic(sr):
		return "", "", "sr_cyrillic"
	case !hasCyrillic(ru) && (!latinOnly(ru) || !sharedWords(ru, sr)):
		// A Russian name may be all Latin when it is made of names
		// ("IPO Anthropic", "GTA VI"); those words then recur in the Serbian one.
		// A Latin phrase of ordinary words is another language and is dropped.
		return "", "", "ru_latin"
	}
	return ru, sr, ""
}

// sharedWords reports whether every word of a appears in b, ignoring case.
func sharedWords(a, b string) bool {
	split := func(s string) []string {
		return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	}
	in := map[string]bool{}
	for _, w := range split(b) {
		in[w] = true
	}
	words := split(a)
	for _, w := range words {
		if !in[w] {
			return false
		}
	}
	return len(words) > 0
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

// latinOnly reports whether every letter of s is in the Latin script.
func latinOnly(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) && !unicode.Is(unicode.Latin, r) {
			return false
		}
	}
	return true
}
