package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// Multi-line input. After each line the REPL asks scanInput whether the
// text so far is a complete command; if not, it shows the continuation
// prompt and appends the next line (joined with "\n") until it is.
//
// The scanner is deliberately separate from tokenize: it only needs to
// know about quotes, backslash escapes, $( ) nesting and trailing
// operators, and keeping it self-contained means it doesn't depend on how
// the tokenizer handles command substitution.

const defaultContinuationPrompt = "> "

// continuationPrompt returns the prompt shown while a command is being
// continued: $GISH_PS2 if it is set (even to ""), otherwise "> ".
func continuationPrompt() string {
	if p, ok := os.LookupEnv("GISH_PS2"); ok {
		return p
	}
	return defaultContinuationPrompt
}

// scanFrame kinds. frameTop and frameSubst/frameParen are "command"
// contexts where quotes, operators and newlines are significant.
type frameKind byte

const (
	frameTop    frameKind = iota
	frameSingle           // inside '...'
	frameDouble           // inside "..."
	frameSubst            // inside $( ... )
	frameParen            // a bare ( ... ) nested inside $( ), e.g. $(( 1+2 ))
)

// cmdState records the last significant thing seen in a command context,
// which decides what an unquoted newline means.
type cmdState byte

const (
	atStart   cmdState = iota // nothing yet, or just after ; or &
	afterWord                 // after part of a word
	afterOp                   // after |, |&, && or ||: the command must go on
)

type scanFrame struct {
	kind  frameKind
	state cmdState
}

// scanResult is what scanInput found.
type scanResult struct {
	// Incomplete is true if more input is needed.
	Incomplete bool
	// Want is the closing character an incomplete command is waiting for
	// (', " or )), or "" when it is waiting because of a trailing
	// backslash or operator.
	Want string
	// Joined is the command with continuation lines joined the way bash
	// joins them. Only meaningful when Incomplete is false.
	Joined string
}

// scanInput reports whether s (one or more lines separated by "\n") is a
// complete command, and joins its lines:
//
//   - backslash-newline outside quotes or inside "..." is removed;
//   - a newline inside '...' or "..." is kept as part of the string
//     (and so is a backslash before it, inside '...');
//   - an unquoted newline after a trailing |, |&, && or || becomes a
//     space; inside $( ) a newline after a command becomes "; ", as bash
//     treats it as a command separator there.
//
// s is incomplete if it ends with an unescaped, unquoted backslash, leaves
// a quote or $( open, or ends with one of those operators.
func scanInput(s string) scanResult {
	var b strings.Builder
	stack := []scanFrame{{kind: frameTop}}
	trailingBackslash := false

	push := func(k frameKind) { stack = append(stack, scanFrame{kind: k}) }
	pop := func() {
		if len(stack) > 1 {
			stack = stack[:len(stack)-1]
		}
	}

	for i := 0; i < len(s); i++ {
		c := s[i]
		f := &stack[len(stack)-1]
		hasNext := i+1 < len(s)

		switch f.kind {
		case frameSingle:
			// Nothing is special inside single quotes but the closing quote.
			b.WriteByte(c)
			if c == '\'' {
				pop()
			}
			continue

		case frameDouble:
			switch {
			case c == '\\' && !hasNext:
				trailingBackslash = true
				b.WriteByte(c)
			case c == '\\' && s[i+1] == '\n':
				i++ // line continuation: drop both
			case c == '\\':
				b.WriteByte(c)
				b.WriteByte(s[i+1])
				i++
			case c == '"':
				b.WriteByte(c)
				pop()
			case c == '$' && hasNext && s[i+1] == '(':
				b.WriteString("$(")
				i++
				push(frameSubst)
			default:
				b.WriteByte(c)
			}
			continue
		}

		// A command context: top level, $( ) or ( ) inside it.
		switch c {
		case '\\':
			switch {
			case !hasNext:
				trailingBackslash = true
				b.WriteByte(c)
			case s[i+1] == '\n':
				i++ // line continuation: drop both, state unchanged
			default:
				b.WriteByte(c)
				b.WriteByte(s[i+1])
				i++
				f.state = afterWord
			}
		case '\'':
			b.WriteByte(c)
			f.state = afterWord
			push(frameSingle)
		case '"':
			b.WriteByte(c)
			f.state = afterWord
			push(frameDouble)
		case '$':
			b.WriteByte(c)
			f.state = afterWord
			if hasNext && s[i+1] == '(' {
				b.WriteByte('(')
				i++
				push(frameSubst)
			}
		case '(':
			// Grouping isn't supported at the top level, so only count
			// parentheses inside $( ), where they must balance.
			b.WriteByte(c)
			f.state = afterWord
			if f.kind != frameTop {
				push(frameParen)
			}
		case ')':
			b.WriteByte(c)
			if f.kind == frameSubst || f.kind == frameParen {
				pop()
			} else {
				f.state = afterWord
			}
		case '|':
			b.WriteByte(c)
			if hasNext && (s[i+1] == '|' || s[i+1] == '&') {
				b.WriteByte(s[i+1])
				i++
			}
			f.state = afterOp
		case '&':
			b.WriteByte(c)
			if hasNext && s[i+1] == '&' {
				b.WriteByte('&')
				i++
				f.state = afterOp
			} else {
				f.state = atStart
			}
		case ';':
			b.WriteByte(c)
			f.state = atStart
		case '\n':
			if f.state == afterWord {
				b.WriteString("; ")
				f.state = atStart
			} else {
				b.WriteByte(' ')
			}
		case ' ', '\t':
			b.WriteByte(c)
		default:
			b.WriteByte(c)
			f.state = afterWord
		}
	}

	if inner := stack[len(stack)-1]; len(stack) > 1 {
		want := ")"
		switch inner.kind {
		case frameSingle:
			want = "'"
		case frameDouble:
			want = `"`
		}
		return scanResult{Incomplete: true, Want: want}
	}
	if trailingBackslash || stack[0].state == afterOp {
		return scanResult{Incomplete: true}
	}
	return scanResult{Joined: b.String()}
}

// incompleteError reports end of input in the middle of a multi-line
// command.
type incompleteError struct {
	want string
}

func (e *incompleteError) Error() string {
	if e.want == "" {
		return "gish: syntax error: unexpected end of file"
	}
	return fmt.Sprintf("gish: unexpected EOF while looking for matching `%s'", e.want)
}

// readCommand reads one complete, possibly multi-line, command. readLine
// is called with prompt for the first line and continuationPrompt() for
// each following one. It returns the joined command (whitespace-trimmed;
// "" for a blank line) and how many lines it read.
//
// An error from the first line is returned as is (io.EOF at the end of
// input). io.EOF on a continuation line becomes an *incompleteError; any
// other error (such as term.ErrInterrupt) is returned as is. In every
// error case the partial command is discarded.
func readCommand(readLine func(prompt string) (string, error), prompt string) (cmd string, lines int, err error) {
	buf, err := readLine(prompt)
	if err != nil {
		return "", 0, err
	}
	lines = 1
	for {
		res := scanInput(buf)
		if !res.Incomplete {
			return strings.TrimSpace(res.Joined), lines, nil
		}
		next, err := readLine(continuationPrompt())
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = &incompleteError{want: res.Want}
			}
			return "", lines, err
		}
		lines++
		buf += "\n" + next
	}
}
