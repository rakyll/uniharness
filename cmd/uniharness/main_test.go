package main

import (
	"context"
	"errors"
	"testing"

	"github.com/rakyll/uniharness/internal/harness"
)

type stubHarness struct {
	name      string
	installed bool
}

func (s stubHarness) Name() string        { return s.name }
func (s stubHarness) DisplayName() string { return s.name }
func (s stubHarness) Binary() (string, error) {
	if !s.installed {
		return "", errors.New("not installed")
	}
	return "/usr/bin/" + s.name, nil
}
func (s stubHarness) Run(context.Context, harness.Request, func(harness.Event)) (harness.Result, error) {
	return harness.Result{}, nil
}
func (s stubHarness) Compact(context.Context, harness.Request, func(harness.Event)) (harness.Result, error) {
	return harness.Result{}, nil
}

func TestSelectAgent(t *testing.T) {
	all := []harness.Harness{
		stubHarness{name: "agy", installed: false},
		stubHarness{name: "claude", installed: true},
		stubHarness{name: "codex", installed: true},
	}
	for _, tc := range []struct {
		name string
		want string // "" means error
	}{
		{"", "claude"},
		{" ", "claude"},
		{"agy", "agy"},
		{"claude", "claude"},
		{"codex", "codex"},
		{"gpt", ""},
		{"Claude", ""},
	} {
		got, err := selectAgent(tc.name, all...)
		if (err != nil) != (tc.want == "") || (err == nil && got.Name() != tc.want) {
			t.Errorf("selectAgent(%q) = %v, %v; want %q", tc.name, got, err, tc.want)
		}
	}

	none := []harness.Harness{stubHarness{name: "agy"}, stubHarness{name: "claude"}}
	if _, err := selectAgent("", none...); err == nil {
		t.Fatal("selectAgent with no installed agents succeeded; want error")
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
