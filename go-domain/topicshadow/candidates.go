package topicshadow

import (
	"strings"
	"unicode"
)

func tokenize(text string) map[string]struct{} {
	result := make(map[string]struct{})
	for _, term := range strings.Fields(normalizedPhrase(text)) {
		if len([]rune(term)) < 3 || candidateStopWords[term] {
			continue
		}
		result[term] = struct{}{}
	}
	return result
}

func normalizedPhrase(text string) string {
	parts := strings.FieldsFunc(normalizedText(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	for i, part := range parts {
		parts[i] = conservativeStem(part)
	}
	return strings.Join(parts, " ")
}

func normalizedText(text string) string {
	text = strings.ToLower(text)
	var out strings.Builder
	for _, r := range text {
		if replacement, ok := candidateTransliteration[r]; ok {
			out.WriteString(replacement)
			continue
		}
		out.WriteRune(r)
	}
	return out.String()
}

func conservativeStem(term string) string {
	// Strip only common inflection endings, and only when a useful lexical stem
	// of at least four runes remains. This is deliberately not a lemmatizer.
	for _, suffix := range candidateSuffixes {
		if !strings.HasSuffix(term, suffix) {
			continue
		}
		stem := strings.TrimSuffix(term, suffix)
		if len([]rune(stem)) >= 4 {
			return stem
		}
	}
	return term
}

var candidateTransliteration = map[rune]string{
	'а': "a", 'б': "b", 'в': "v", 'г': "g", 'д': "d", 'ђ': "dj", 'е': "e", 'ё': "yo",
	'ж': "zh", 'з': "z", 'и': "i", 'й': "j", 'ј': "j", 'к': "k", 'л': "l", 'љ': "lj", 'м': "m",
	'н': "n", 'њ': "nj", 'о': "o", 'п': "p", 'р': "r", 'с': "s", 'т': "t", 'ћ': "c",
	'у': "u", 'ф': "f", 'х': "h", 'ц': "c", 'ч': "c", 'џ': "dz", 'ш': "s", 'щ': "shh",
	'ы': "y", 'э': "e", 'ю': "yu", 'я': "ya", 'ъ': "", 'ь': "",
	'č': "c", 'ć': "c", 'đ': "dj", 'š': "s", 'ž': "zh",
}

var candidateStopWords = map[string]bool{
	"and": true, "the": true, "for": true, "with": true, "from": true,
	"za": true, "na": true, "pri": true, "iz": true, "dlya": true, "od": true, "i": true, "u": true, "do": true, "po": true,
}

var candidateSuffixes = []string{
	"ovima", "evima", "ijama", "ami", "yami", "ima", "ama", "ove", "ovi", "evi", "ova", "eva", "om", "em",
	"ostyu", "eniya", "enie", "ogo", "emu", "ymi", "imi", "aya", "yaya", "oye", "eye", "ov", "ev",
	"ami", "y", "a", "e", "i", "u",
}
