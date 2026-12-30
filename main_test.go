package main

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMain(m *testing.M) {
	tmp, err := os.MkdirTemp("", "gish-test-*")
	if err != nil {
		panic(err)
	}
	historyFile = filepath.Join(tmp, "history")
	// Tests never write JS traces; trace_test.go re-enables them per test.
	os.Setenv("GISH_TRACES", "0")
	os.Setenv("GISH_TRACE_DIR", filepath.Join(tmp, "traces"))
	// Keep InitScripting off the real user's config: it would otherwise
	// create ~/.config/gish and run whatever init.js is there, whose aliases
	// and commands can change what tests see.
	os.Setenv("GISH_CONFIG_DIR", filepath.Join(tmp, "config"))
	code := m.Run()
	os.RemoveAll(tmp)
	os.Exit(code)
}

// isolateGlobals snapshots the package-level shell state a test can change
// (aliases, builtins, the JS runtime and what hangs off it, history settings,
// the last exit code, the environment and the working directory) and restores it when the test
// ends. Tests that run JS or shell code must call it (initTestVM does), or
// what they register leaks into later tests and into later runs of the same
// test under -count=N.
func isolateGlobals(t *testing.T) {
	t.Helper()
	origAliases := maps.Clone(aliases)
	origBuiltins := maps.Clone(Builtins)
	origCompleters := maps.Clone(completers)
	origModules := maps.Clone(modules)
	origVM, origPrompt := jsVM, promptFn
	origErrOut, origPromptErr := scriptErrOut, lastPromptErr
	origHistFile, origHistMax := historyFile, historyMax
	origExit := lastExitCode
	origEnv := os.Environ()
	origWd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(origWd); err != nil {
			t.Errorf("restore cwd: %v", err)
		}
		jsmu.Lock()
		defer jsmu.Unlock()
		aliases = origAliases
		Builtins = origBuiltins
		completers = origCompleters
		modules = origModules
		jsVM, promptFn = origVM, origPrompt
		scriptErrOut, lastPromptErr = origErrOut, origPromptErr
		historyFile, historyMax = origHistFile, origHistMax
		lastExitCode = origExit
		restoreEnv(origEnv)
	})
}

// restoreEnv makes the process environment exactly env (as from os.Environ).
func restoreEnv(env []string) {
	want := make(map[string]string, len(env))
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		want[k] = v
	}
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if k == "" {
			continue // Windows per-drive cwd entries such as "=C:"
		}
		if _, ok := want[k]; !ok {
			os.Unsetenv(k)
		}
	}
	for k, v := range want {
		if k != "" && os.Getenv(k) != v {
			os.Setenv(k, v)
		}
	}
}

// setHistoryFile points the history file at path for the rest of the test.
func setHistoryFile(t *testing.T, path string) {
	t.Helper()
	orig := historyFile
	historyFile = path
	t.Cleanup(func() { historyFile = orig })
}
