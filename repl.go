package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	xterm "golang.org/x/term"

	"gish/internal/term"
)

type readWriter struct {
	io.Reader
	io.Writer
}

func RunREPL(ctx *ExecCtx) {
	if f, ok := ctx.In.(*os.File); ok && xterm.IsTerminal(int(f.Fd())) {
		runRawREPL(ctx)
		return
	}
	runScannerREPL(ctx)
}

func execLine(line string, ctx *ExecCtx) {
	skipHistory := false
	if expanded, ok := expandHistory(line); ok {
		fmt.Fprintln(ctx.Out, expanded)
		line = expanded
		skipHistory = true
	}

	dir, _ := os.Getwd()
	start := time.Now()
	code, ok := runList(line, ctx)
	if !ok {
		return
	}

	if !skipHistory {
		appendHistory(HistoryEntry{
			Command:   line,
			Dir:       dir,
			ExitCode:  code,
			StartTime: start,
			EndTime:   time.Now(),
			SessionID: sessionID,
		})
	}
}

func runRawREPL(ctx *ExecCtx) {
	in := ctx.In.(*os.File)
	fd := int(in.Fd())
	origState, err := xterm.MakeRaw(fd)
	if err != nil {
		fmt.Fprintf(os.Stderr, "gish: failed to set raw mode: %v\n", err)
		os.Exit(1)
	}
	defer xterm.Restore(fd, origState)

	t := term.NewTerminal(readWriter{in, ctx.Out}, "gish> ")
	t.AutoCompleteCallback = completeLine
	t.PreKeyCallback = func(string, int, rune) { clearListing() }
	completionOut = ctx.Out
	completionTerm = t

	termCtx := &ExecCtx{
		In:       in,
		Out:      t,
		ErrOut:   t,
		SystemIO: ctx,
		RestoreTerm: func() func() {
			xterm.Restore(fd, origState)
			return func() { xterm.MakeRaw(fd) } //nolint:errcheck
		},
	}

	if w, h, err := xterm.GetSize(fd); err == nil {
		t.SetSize(w, h)
		completionWidth = w
	}

	watchWinch(func() {
		if w, h, err := xterm.GetSize(fd); err == nil {
			t.SetSize(w, h)
			completionWidth = w
		}
	})

	history := newTermHistory()
	t.History = history

	InitScripting(termCtx)

	readLine := func(prompt string) (string, error) {
		t.SetPrompt(prompt)
		line, err := t.ReadLine()
		lastListingLines = 0
		return line, err
	}

	for {
		line, n, err := readCommand(readLine, JSPrompt())
		var incomplete *incompleteError
		switch {
		case errors.Is(err, term.ErrInterrupt):
			// Ctrl+C abandons the whole command, however many lines in.
			history.collapse(n, "")
			continue
		case errors.As(err, &incomplete):
			// Ctrl+D on a continuation line: like bash, report it and
			// discard the command rather than exiting.
			fmt.Fprintln(t, incomplete)
			history.collapse(n, "")
			continue
		case err != nil:
			return
		}
		if n > 1 {
			// Up-arrow should recall the command as a whole, as it is
			// saved to the history file, not its separate lines.
			history.collapse(n, line)
		}

		if line != "" {
			execLine(line, termCtx)
		}
	}
}

func runScannerREPL(ctx *ExecCtx) {
	InitScripting(ctx)
	scanner := bufio.NewScanner(ctx.In)
	readLine := func(prompt string) (string, error) {
		fmt.Fprint(ctx.Out, prompt)
		if !scanner.Scan() {
			return "", io.EOF
		}
		return scanner.Text(), nil
	}
	for {
		line, _, err := readCommand(readLine, JSPrompt())
		if err != nil {
			var incomplete *incompleteError
			if errors.As(err, &incomplete) {
				fmt.Fprintln(ctx.ErrOut, incomplete)
			}
			return
		}

		if line != "" {
			execLine(line, ctx)
		}
	}
}

// runList tokenizes line and runs it as a command list, returning the exit
// code of the last item that ran. ok is false if the line had a syntax
// error (already reported to ctx.ErrOut). It is used for prompt lines and
// for the text of $(...).
func runList(line string, ctx *ExecCtx) (code int, ok bool) {
	tokens, err := tokenize(line)
	if err != nil {
		fmt.Fprintf(ctx.ErrOut, "%v\n", err)
		return 0, false
	}
	// Aliases expand before the line is split so a body may itself hold
	// ;, && or || (alias up='git pull && git push'), and so the body's own
	// $VARs are expanded when its item runs.
	tokens, err = expandAliases(tokens)
	if err != nil {
		fmt.Fprintf(ctx.ErrOut, "%v\n", err)
		return 0, false
	}
	items, err := splitList(tokens)
	if err != nil {
		fmt.Fprintf(ctx.ErrOut, "%v\n", err)
		return 0, false
	}

	// Each item is expanded just before it runs, so $? and the working
	// directory reflect the items before it. An item skipped by && or ||
	// leaves the status of the last item that did run.
	for _, item := range items {
		if item.Op == TokenAnd && code != 0 || item.Op == TokenOr && code == 0 {
			continue
		}
		c, ok := execItem(item.Tokens, line, ctx)
		if !ok {
			return 0, false
		}
		code = c
	}
	return code, true
}

// execItem expands, parses and runs one command or pipeline of a command
// list and returns its exit code. ok is false if the item could not be
// built (a syntax error was reported), which abandons the rest of the line.
func execItem(tokens []Token, line string, ctx *ExecCtx) (code int, ok bool) {
	// Command substitutions run first; their output is marked escaped so
	// the later passes leave it alone.
	tokens, substCode, substRan, err := expandSubsts(tokens, ctx)
	if err != nil {
		return 0, false
	}
	if len(tokens) == 0 {
		// Only substitutions that produced nothing: no command to run,
		// and the status is theirs.
		recordExitCode(substCode)
		return substCode, true
	}
	tokens = expandTildes(tokens)
	tokens = expandVars(tokens)
	tokens = expandGlobs(tokens)
	tokens, redirects, err := extractRedirects(tokens)
	if err != nil {
		fmt.Fprintf(ctx.ErrOut, "%v\n", err)
		return 0, false
	}
	if len(tokens) == 0 {
		fmt.Fprintln(ctx.ErrOut, "syntax error: redirection without a command")
		return 0, false
	}

	exe, background, err := parseTokens(tokens, line)
	if err != nil {
		fmt.Fprintf(ctx.ErrOut, "%v\n", err)
		return 0, false
	}
	if background {
		// Running it in the foreground would block the prompt, which is
		// not what a trailing & asks for. Refuse until job control exists.
		fmt.Fprintln(ctx.ErrOut, "gish: background jobs (&) are not supported yet")
		return 0, false
	}
	attachRedirects(exe, redirects)

	if err := exe.Exec(ctx); err != nil {
		fmt.Fprintf(ctx.ErrOut, "%v\n", err)
		code = exitCode(err)
	} else if c, ok := exe.(*Command); ok && len(c.Tokens) == 0 && substRan {
		// As in bash, a line of only assignments takes the status of its
		// last command substitution.
		code = substCode
	}
	recordExitCode(code)
	return code, true
}
