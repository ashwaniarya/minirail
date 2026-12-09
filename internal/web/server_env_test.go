package web

import (
	"testing"

	"minirail/internal/apps"
)

func TestParseEnvKeepsEqualsInValues(t *testing.T) {
	env, err := apps.ParseEnv("A=b=c\n# comment\nB={\"k\":\"v=1\"}\n")
	if err != nil || env["A"] != "b=c" || env["B"] != "{\"k\":\"v=1\"}" {
		t.Fatalf("got %v err %v", env, err)
	}
}
