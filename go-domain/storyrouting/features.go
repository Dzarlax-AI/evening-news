package storyrouting

import (
	"regexp"
	"strings"
	"unicode"
)

type keys map[string]bool

var wordRE = regexp.MustCompile("[a-zа-я0-9]{3,}")
var baselineStop = keys{}
var placeRE = regexp.MustCompile(`(?:^|\s)(?:в|В|у|У|из|Из|около|под|близ|возле|на территории|городе|районе|поселке|селе)\s+([А-ЯЁA-Z][а-яёa-z]{3,})`)
var titlePair9 = regexp.MustCompile(`[A-ZА-ЯЁ][a-zа-яёA-Z0-9]+[ -][A-ZА-ЯЁ][a-zа-яёA-Z0-9]+`)
var incident9 = regexp.MustCompile(`взрыв|пожар|землетряс|наводнен|крушени|обрушени|авари`)
var recovery10 = regexp.MustCompile(`экстренн.{0,18}служб|скор.{0,8} помощ|эвакуац|пострадав|спасател|ущерб|восстанов.{0,25}(дом|жиль)|размещен.{0,20}сем|разрушен.{0,15}дом|ликвидац.{0,15}последств`)
var edition10 = regexp.MustCompile(`\b[A-Z][a-zA-Z0-9]+(?: [A-Z][A-Za-z0-9/]+)? 20[0-9]{2}\b`)

func init() {
	for _, s := range strings.Fields("это его они как при для уже что или она год под серби сообщ после будет котор также новой между стран власти компан евро") {
		baselineStop[s] = true
	}
}
func lower(s string) string { return strings.ReplaceAll(strings.ToLower(s), "ё", "е") }
func stem(w string) string {
	r := []rune(w)
	if len(r) > 5 && unicode.Is(unicode.Cyrillic, r[0]) {
		return string(r[:5])
	}
	return w
}
func lex(s string) keys {
	m := keys{}
	for _, w := range wordRE.FindAllString(lower(s), -1) {
		if !baselineStop[w] && !baselineStop[stem(w)] {
			m[stem(w)] = true
		}
	}
	return m
}

func features(d Document) map[string]int {
	t := d.Title + " " + d.Summary
	m := map[string]int{}
	for k := range lex(t + " " + strings.Join(d.Anchors, " ")) {
		m[k] = 1
	}
	for k := range lex(d.Title + " " + strings.Join(d.Anchors, " ")) {
		m[k] = 3
	}
	for _, k := range placeRE.FindAllStringSubmatch(t, -1) {
		m[stem(lower(k[1]))] = 4
	}
	for _, k := range titlePair9.FindAllString(d.Title, -1) {
		m[lower(k)] = 5
	}
	for _, k := range edition10.FindAllString(t, -1) {
		m[lower(k)] = 5
	}
	if x := incident9.FindString(lower(t)); x != "" {
		m[x] = 4
	}
	return m
}

// Exclude promotional and boilerplate items from both sides of a match.
var promotion = regexp.MustCompile("(?i)крипто.?обмен|обмен.{0,12}криптовалют|выгодн.{0,4} (завтрак|сет|предложени)|промокод|специальн.{0,4} предложени|скидк.{0,8} по коду|обмен.{0,15}usdt|закажите|пишите в лич|access denied|just a moment|страница недоступна")
var routeTo = regexp.MustCompile("(?i)рейс.{0,65} в ([а-яёa-z]{4,})")
var tenderObject = regexp.MustCompile("трамва|троллейбус|электробус|автобус")
var corp = regexp.MustCompile("прода[жт]|дол[ияю]|покупк|санкци|лицензи|переработ|приостан|возобнов|выкуп|поставк|владел")
var proper = regexp.MustCompile("[А-ЯЁ][а-яё]{3,}|[A-ZА-ЯЁ]{3,}")

func distinctObjects(a, b string) bool {
	x, y := routeTo.FindStringSubmatch(a), routeTo.FindStringSubmatch(b)
	if len(x) > 1 && len(y) > 1 && x[1] != y[1] {
		return true
	}
	return tenderObject.MatchString(a) && tenderObject.MatchString(b) && tenderObject.FindString(a) != tenderObject.FindString(b)
}
func identifierWords(s string) keys {
	m := keys{}
	for _, word := range proper.FindAllString(s, -1) {
		k := stem(lower(word))
		if !baselineStop[k] && !strings.Contains("белгр росси сша европ мэрия прави гражд жител после глава", k) {
			m[k] = true
		}
	}
	return m
}
