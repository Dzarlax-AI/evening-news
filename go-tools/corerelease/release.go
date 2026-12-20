// Package corerelease publishes only images verified by an acceptance receipt.
package corerelease

import (
	"os/exec"
	"regexp"
)

type Image struct{ Target, Local, Repository string }

var Images = []Image{{"web", "evening-news-web:consolidation-fixture", "dzarlax-ai/rss-web"}, {"background", "evening-news-background:consolidation-fixture", "dzarlax-ai/rss-background"}, {"executor", "evening-news-executor:consolidation-fixture", "dzarlax-ai/rss-summarizer"}}
var revisionPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
var idPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
var digestPattern = regexp.MustCompile(`digest:\s*(sha256:[0-9a-f]{64})\b`)

type Runner func(args ...string) (string, error)

func Docker(args ...string) (string, error) {
	out, e := exec.Command("docker", args...).CombinedOutput()
	return string(out), e
}
