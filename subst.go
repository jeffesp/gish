package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
)

// maxSubstDepth bounds nested command substitutions, so an alias that
// substitutes itself (alias x='echo $(x)') fails instead of recursing
// forever.
const maxSubstDepth = 64

var substDepth int

// errSubstAborted means a command substitution's text could not be parsed.
// The error was already reported, and the command it is in does not run.
var errSubstAborted = errors.New("command substitution failed")

// runSubst runs cmd as a gish command line with its stdout captured, and
// returns that output without trailing newlines, plus its exit code. stdin
// and stderr are the caller's. The working directory and environment are
// put back afterwards.
func runSubst(cmd string, ctx *ExecCtx) (string, int, error) {
	if substDepth >= maxSubstDepth {
		fmt.Fprintln(ctx.ErrOut, "gish: command substitution nested too deeply")
		return "", 0, errSubstAborted
	}
	substDepth++
	defer func() { substDepth-- }()

	// Like bash's subshell, a cd or assignment inside doesn't outlive it.
	if dir, err := os.Getwd(); err == nil {
		defer os.Chdir(dir) //nolint:errcheck
	}
	environ := os.Environ()
	defer func() {
		if !slices.Equal(environ, os.Environ()) {
			os.Clearenv()
			for _, kv := range environ {
				k, v, _ := strings.Cut(kv, "=")
				os.Setenv(k, v) //nolint:errcheck
			}
		}
	}()

	var buf bytes.Buffer
	sub := *ctx
	sub.Out = &buf
	if ctx.SystemIO != nil {
		sys := *ctx.SystemIO
		sys.Out = &buf
		sub.SystemIO = &sys
	}
	code, ok := runList(cmd, &sub)
	if !ok {
		return "", 0, errSubstAborted
	}
	return strings.TrimRight(buf.String(), "\n"), code, nil
}

// expandSubsts runs the $(...) command substitutions in tokens, left to
// right, and replaces each with its output. Output from a quoted
// substitution, or one in an assignment, stays in its word; unquoted
// output is split into words on spaces, tabs and newlines. Output bytes
// are marked as escaped, so they are never tilde-, variable- or
// glob-expanded afterwards.
//
// status is the exit code of the last substitution and ran reports whether
// any ran. $? is left as it was before the substitutions, so later words
// still see the previous command's status.
func expandSubsts(tokens []Token, ctx *ExecCtx) (out []Token, status int, ran bool, err error) {
	saved := lastExitCode
	defer func() {
		if ran {
			recordExitCode(saved)
		}
	}()

	for _, t := range tokens {
		if len(t.Substs) == 0 {
			out = append(out, t)
			continue
		}

		escaped := make([]bool, len(t.Value))
		for _, e := range t.Escapes {
			if e >= 0 && e < len(escaped) {
				escaped[e] = true
			}
		}

		// A word may become several fields when unquoted output is split.
		type field struct {
			b       strings.Builder
			escapes []int
			quoted  bool
		}
		fields := []*field{{}}
		cur := fields[0]
		next := func() {
			cur = &field{}
			fields = append(fields, cur)
		}
		writeLiteral := func(from, to int) {
			for k := from; k < to; k++ {
				if escaped[k] {
					cur.escapes = append(cur.escapes, cur.b.Len())
				}
				cur.b.WriteByte(t.Value[k])
			}
		}
		writeOutput := func(s string) {
			for k := 0; k < len(s); k++ {
				cur.escapes = append(cur.escapes, cur.b.Len())
				cur.b.WriteByte(s[k])
			}
		}

		pos := 0
		for _, s := range t.Substs {
			writeLiteral(pos, s.Start)
			pos = s.End

			res, code, err := runSubst(s.Cmd, ctx)
			if err != nil {
				return nil, 0, ran, err
			}
			status, ran = code, true

			if s.Quoted || t.Kind != TokenWord {
				writeOutput(res)
				cur.quoted = true
				continue
			}
			words := strings.FieldsFunc(res, isFieldSep)
			if res != "" && isFieldSep(rune(res[0])) {
				next()
			}
			for i, w := range words {
				if i > 0 {
					next()
				}
				writeOutput(w)
			}
			if len(words) > 0 && isFieldSep(rune(res[len(res)-1])) {
				next()
			}
		}
		writeLiteral(pos, len(t.Value))

		for _, f := range fields {
			// An unquoted substitution that produced nothing leaves no
			// word behind; a quoted one leaves an empty word.
			if f.b.Len() == 0 && !f.quoted && t.Kind == TokenWord {
				continue
			}
			out = append(out, Token{Kind: t.Kind, Value: f.b.String(), Escapes: f.escapes})
		}
	}
	return out, status, ran, nil
}

func isFieldSep(r rune) bool {
	return r == ' ' || r == '\t' || r == '\n'
}
