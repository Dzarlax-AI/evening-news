package storynames

import (
	"context"
	"errors"

	"github.com/Dzarlax-AI/evening-news/go-domain/storypilot"
)

// storypilotConfigError produces the provider's own configuration error by
// calling a Provider without a key function, so no network call is made.
func storypilotConfigError() error {
	p := &storypilot.Provider{}
	err := p.Ask(context.Background(), "x", map[string]any{}, schema, &answer{}, maxTokens)
	if !storypilot.LibraryConfigError(err) {
		panic(errors.New("expected configuration error"))
	}
	return err
}
