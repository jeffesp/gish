# Gish Codebase Review

## Design Issues

### Global jsVM singleton is fragile

scripting.go:16 — InitScripting replaces the global jsVM on every call. Any builtin registered via gish.register() captures the JS callback from the old runtime, but builtinJS uses the new runtime. In production this is called once, but it's a footgun for testing and future changes.


### gish.source resolves relative paths against the current directory

This works inside `init.js` (gish changes into the config directory while it runs) but not from a registered command or later call, where the cwd is wherever the user is. Resolving against the config dir instead would change the documented behavior, so it is left alone for now.

### ~~Terminal title escape injection~~ — resolved

`sanitizeTitle` (builtins.go) strips control characters from `title` and `gish.title` text.

### gish.register callbacks use ctx.Out from registration time, not invocation time

scripting.go:36-61 — `gish.print`/`gish.println` are closed over the `ctx` passed to `setupAPI`. If you register a command, then later pipe it (e.g., `mycommand | grep x`), the callback's `gish.println` still writes to the original terminal writer, not the pipe. The command itself receives a `bCtx` with the correct pipe, but the gish.print functions ignore it.

### ~~Completion's Ctrl+C/Enter handling works by pre-filtering raw bytes~~ — resolved by forking x/term's terminal.go

`internal/term` now carries gish's own copy of x/term's `terminal.go` (see its package doc comment). `ctrlCFilter` (ctrlc.go) and `enterFilter` (complete.go) are gone: Ctrl+C is a real `case keyCtrlC` in `handleKey`'s switch now (fixing the old `t.remainder` bug as a side effect, since it no longer returns early from `readLine` and skips its bookkeeping), and a new `PreKeyCallback` field fires for every decoded key — including ones, like Enter, that `AutoCompleteCallback` never sees — so `complete.go` no longer needs to intercept raw bytes to clear a stale listing.

Completion also no longer guesses the cursor's screen column from `completionPrompt`'s length: `term.Terminal` exposes a `CursorColumn()` accessor now, and `printCandidatesBelow` reads the real position straight off it.

Still open: arrows, Home/End, Delete, and Alt+Left/Right are already decoded by `bytesToKey` (and were before the fork). What's actually still unhandled — PageUp/PageDown/Insert (`\x1b[5~`/`\x1b[6~`/`\x1b[2~`) and function keys — fall through to the generic ending-byte scan and collapse to `keyUnknown`. Straightforward to add now that we own the file — just not needed yet.

### ~~Tests mutate global state without cleanup guards~~ — resolved

`isolateGlobals` (main_test.go) snapshots aliases, `Builtins`, the JS runtime (`jsVM`, `promptFn`, completers, the module cache), history settings, the last exit code, the environment and the cwd, and restores them in `t.Cleanup`. `initTestVM`, `runConsole` and every test that runs shell lines call it, and `TestMain` points `GISH_CONFIG_DIR` at a temp dir so the user's own init.js is never loaded. `go test -count=N` and `-shuffle=on` now pass (previously `TestScriptedCompletionFollowsAlias`'s `gish.alias` calls leaked into the second run of `TestCommandCandidates`). The state is still process-global, so `t.Parallel()` remains unsafe for these tests.

## Missing Features (acknowledged in README/plans)

### ~~No ~ in cd~~ — resolved

`expandTildes` (token.go) expands a leading `~`, `~/...`, or `~user` in unquoted words for every command, before variable and glob expansion (so `~/*.go` globs, and a `$VAR` whose value starts with `~` stays literal). Path completion also understands `~/` (see `fileCandidates`). Not supported: `~+`/`~-`, and `~` or `~user` inside assignments or after `:`.

### ~~Prompt function can fail~~ — resolved

A failing prompt function is now reported once per distinct error even when `GISH_TRACES=0` (previously it was only reported when a trace file was written).

### ~~No multi-line input / line continuation~~ — resolved

`readCommand` (multiline.go) keeps reading lines behind a `GISH_PS2` (default `> `) prompt while `scanInput` finds the input incomplete: a trailing unquoted `\`, an open `'`, `"` or `$(`, or a trailing `|`, `|&`, `&&` or `||`. It joins the lines as bash does and is used by both the raw-terminal and piped-input REPLs. Ctrl+C now makes `term.Terminal.ReadLine` return `ErrInterrupt`, so it abandons the whole command; Ctrl+D on a continuation line reports the missing quote and discards it. The joined command is one history entry (the JSON history file escapes its newlines) and up-arrow draws embedded newlines as `↵`. Not handled: `case ... )` patterns inside `$( )` (their `)` closes the substitution early), backticks, here-documents, and `{`/`}` or `(`/`)` groups, which gish doesn't support anyway.

### ~~No command separators (`;`, `&&`, `||`)~~ — resolved

`;`, `&&` and `||` split a line into pipelines (list.go). Each pipeline is expanded just before it runs, so `$?`, `cd` and globs see the effect of the items before it. Not supported: grouping with `( )` or `{ }`, and `!` negation.

### ~~No command substitution or `VAR=value cmd`~~ — resolved

`$(...)` is recorded by the tokenizer (`Token.Substs`) and run by `expandSubsts` (subst.go) as the first expansion pass of each item, through the same `runList` as prompt lines. Leading `NAME=value` words become `TokenAssign` and end up in `Command.Env`; `export` is a builtin. Not supported: backticks, `$((...))`, `<(...)`, `~` in assignment values. Substitutions run in-process rather than in a forked subshell: cwd and environment are restored afterwards, but JS state and aliases are not.

Along the way, escape offsets now survive variable expansion (`expandValue` returns them), so `f\*` and `$X\*` no longer glob, and single-quoted text inside a mixed word (`a'$b'`) stays literal.

### expandHistory re-reads the history file on every invocation

history.go:169-193 — Every `!!` or `!prefix` calls `loadHistory()`, which opens and parses the entire history file. For a long-running session with large history, this is needlessly expensive. The in-memory `termHistory` exists but isn't used for expansion.

## Test Gaps

- signals.go — Completely untested. Signal forwarding to child processes is critical correctness code.
- Pipeline error paths — Failed stage, command-not-found in a stage, and kill-on-failure are covered. Missing: pipe creation failure.
- exec builtin — Understandably hard to test (syscall.Exec replaces the process), but could be tested up to the LookPath call.
- builtinCd — No test for `cd -` or `cd` with no args (home directory). OLDPWD behavior is uncovered.
- Alias recursion — The loop-prevention logic is tested implicitly via the alias expansion tests, but there's no explicit test that deeply-nested or mutually-recursive aliases terminate.
- Glob expansion — `expandGlobs` has no tests. The dot-file exclusion logic and error-path (glob returns error) are uncovered.
