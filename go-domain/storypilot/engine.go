package storypilot

import (
	"regexp"
	"strings"
)

var sensitive = regexp.MustCompile(`(?i)https?://\S+|[\w.-]*@[\w.-]+|(?:\+?\d[ ()-]?){9,}`)

func redact(s string) string {
	return strings.Join(strings.Fields(sensitive.ReplaceAllString(s, "[…]")), " ")
}
