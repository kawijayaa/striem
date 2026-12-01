package main

import "testing"

func TestEnvOrDefault(t *testing.T) {
	const name = "STRIEM_TEST_SETTING"
	t.Setenv(name, "")
	if got := envOrDefault(name, "fallback"); got != "fallback" {
		t.Fatalf("empty environment value = %q, want fallback", got)
	}
	t.Setenv(name, "configured")
	if got := envOrDefault(name, "fallback"); got != "configured" {
		t.Fatalf("configured environment value = %q, want configured", got)
	}
}

func TestEnvBool(t *testing.T) {
	const name = "STRIEM_TEST_BOOL"
	for value, want := range map[string]bool{"": false, "true": true, " 1 ": true, "false": false} {
		t.Setenv(name, value)
		if got, err := envBool(name); err != nil || got != want {
			t.Errorf("envBool(%q) = %v, %v; want %v", value, got, err, want)
		}
	}
	t.Setenv(name, "yes please")
	if _, err := envBool(name); err == nil {
		t.Error("an invalid boolean was accepted")
	}
}
