package main

import (
	"strings"
	"testing"

	"github.com/rakyll/uniharness/internal/harness"
)

func TestAllowedAgents(t *testing.T) {
	all := []harness.Harness{&harness.Claude{}, &harness.Codex{}, &harness.Antigravity{}}
	for _, tc := range []struct {
		allow string
		want  string // "" means an error
	}{
		{"", "claude,codex,agy"},
		{" ", "claude,codex,agy"},
		{"claude", "claude"},
		{"codex, claude", "claude,codex"},
		{"claude,claude", "claude"},
		{"any", ""},
		{"claude,", ""},
		{"gpt", ""},
		{"Claude", ""},
	} {
		got, err := allowedAgents(tc.allow, all...)
		var names []string
		for _, h := range got {
			names = append(names, h.Name())
		}
		if (err != nil) != (tc.want == "") || strings.Join(names, ",") != tc.want {
			t.Errorf("allowedAgents(%q) = %v, %v; want %q", tc.allow, names, err, tc.want)
		}
	}
}

func TestUIURL(t *testing.T) {
	for _, tc := range []struct {
		addr string
		tls  bool
		want string
	}{
		{"127.0.0.1:7777", false, "http://127.0.0.1:7777/ui"},
		{":7777", false, "http://127.0.0.1:7777/ui"},
		{"0.0.0.0:8443", true, "https://127.0.0.1:8443/ui"},
		{"[::1]:7777", false, "http://[::1]:7777/ui"},
		{"localhost:7777", false, "http://localhost:7777/ui"},
	} {
		if got := uiURL(tc.addr, tc.tls); got != tc.want {
			t.Errorf("uiURL(%q, %v) = %q, want %q", tc.addr, tc.tls, got, tc.want)
		}
	}
}
