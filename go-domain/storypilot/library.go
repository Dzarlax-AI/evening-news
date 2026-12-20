package storypilot

import (
	"errors"
)

// LibraryPending preserves the editorial clock across immutable card revisions.
type LibraryPending = pending

func LibraryInput(title, summary string) (string, string) { return redact(title), redact(summary) }
func LibraryInvalid(err error) bool                       { return errors.Is(err, errInput) || errors.Is(err, errWire) }

func LibraryConfigError(err error) bool { return errors.Is(err, errConfig) }
func LibraryFormatError() error         { return errWire }
