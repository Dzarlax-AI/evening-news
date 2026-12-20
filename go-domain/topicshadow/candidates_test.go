package topicshadow

import (
	"testing"
)

func TestSemanticFactNormalization(t *testing.T) {
	if normalizedPhrase("Београд") != normalizedPhrase("Beograd") || len(tokenize("Beograd")) == 0 {
		t.Fatal("lost Serbian transliteration")
	}
}
