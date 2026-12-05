package harness

import (
	"fmt"
	"sort"
	"strings"
)

// MaxEnvVars bounds the number of environment variables per session.
const MaxEnvVars = 64

// blockedEnv lists variables that would let a client run arbitrary code in
// the harness process regardless of its permission mode (preloaded
// libraries, interpreter startup hooks, shell startup files).
var blockedEnv = map[string]bool{
	"NODE_OPTIONS": true, "BASH_ENV": true, "ENV": true, "PROMPT_COMMAND": true,
	"PYTHONSTARTUP": true, "PERL5OPT": true, "RUBYOPT": true,
}

// ValidateEnv checks user-supplied environment variables for a session.
// They are added to the harness process environment, overriding the
// server's own values with the same name.
func ValidateEnv(env map[string]string) (map[string]string, error) {
	if len(env) == 0 {
		return nil, nil
	}
	if len(env) > MaxEnvVars {
		return nil, fmt.Errorf("at most %d env variables are allowed", MaxEnvVars)
	}
	out := make(map[string]string, len(env))
	for k, v := range env {
		if !envKeyRE.MatchString(k) {
			return nil, fmt.Errorf("invalid env name %q", k)
		}
		if blockedEnv[k] || strings.HasPrefix(k, "LD_") || strings.HasPrefix(k, "DYLD_") {
			return nil, fmt.Errorf("env %s is not allowed", k)
		}
		if err := checkStrings(v); err != nil {
			return nil, fmt.Errorf("env %s: %v", k, err)
		}
		out[k] = v
	}
	return out, nil
}

// environ returns the process environment with env applied on top.
func environ(base []string, env map[string]string) []string {
	if len(env) == 0 {
		return base
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(base)+len(env))
	for _, kv := range base {
		k, _, _ := strings.Cut(kv, "=")
		if _, override := env[k]; !override {
			out = append(out, kv)
		}
	}
	for _, k := range keys {
		out = append(out, k+"="+env[k])
	}
	return out
}
