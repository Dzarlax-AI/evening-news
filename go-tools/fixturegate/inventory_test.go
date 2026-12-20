package fixturegate

import (
	"errors"
	"strings"
	"testing"
)

func TestCheckInventory(t *testing.T) {
	images := map[string]Image{}
	for i, name := range targets {
		images[name] = Image{ID: "sha256:" + strings.Repeat(string(rune('a'+i)), 64)}
	}
	for _, failure := range []string{"", "identity", "inventory"} {
		calls := 0
		err := CheckInventory(images, func(args ...string) (string, error) {
			c := checks[calls/2]
			id := images[c.target].ID
			calls++
			if calls%2 == 1 {
				if args[0] != "image" || args[len(args)-1] != id {
					t.Fatal("expected inspection of captured ID")
				}
				if failure == "identity" {
					return "wrong", nil
				}
				return c.user + " " + c.entrypoint, nil
			}
			if !strings.Contains(strings.Join(args, " "), "--pull never --network none --read-only --entrypoint /bin/sh "+id+" -ec ") {
				t.Fatal("expected isolated local image check")
			}
			if failure == "inventory" {
				return "", errors.New("missing payload")
			}
			return "", nil
		})
		if failure == "" {
			if err != nil || calls != 6 {
				t.Fatalf("checks: calls=%d error=%v", calls, err)
			}
		} else if err == nil || err.Error() != "web_"+failure+"_failed" || calls > 2 {
			t.Fatalf("%s: calls=%d err=%v", failure, calls, err)
		}
	}
}
