package main

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

type BuiltinFunc func(cmd *Command, ctx *ExecCtx) error

var Builtins = map[string]BuiltinFunc{}

func RegisterBuiltin(name string, fn BuiltinFunc) {
	Builtins[name] = fn
}

func init() {
	RegisterBuiltin("set", builtinSet)
	RegisterBuiltin("export", builtinExport)
	RegisterBuiltin("unset", builtinUnset)
	RegisterBuiltin("env", builtinEnv)
	RegisterBuiltin("clear", builtinClear)
	RegisterBuiltin("echo", builtinEcho)
	RegisterBuiltin("cd", builtinCd)
	RegisterBuiltin("exec", builtinExec)
	RegisterBuiltin("exit", builtinExit)
	RegisterBuiltin("title", builtinTitle)
}

func builtinSet(cmd *Command, ctx *ExecCtx) error {
	args := cmd.Args()
	if len(args) != 2 {
		return fmt.Errorf("usage: set KEY VALUE")
	}
	return os.Setenv(args[0].Value, args[1].Value)
}

// builtinExport sets each NAME=value argument in the environment, like an
// assignment-only line. gish has no unexported variables, so a bare NAME
// is accepted and does nothing. With no arguments it prints the
// environment, like env.
func builtinExport(cmd *Command, ctx *ExecCtx) error {
	args := cmd.Args()
	if len(args) == 0 {
		return builtinEnv(cmd, ctx)
	}
	var bad []string
	for _, a := range args {
		name, value, hasValue := strings.Cut(a.Value, "=")
		if !isName(name) {
			bad = append(bad, a.Value)
			continue
		}
		if hasValue {
			if err := os.Setenv(name, value); err != nil {
				return err
			}
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("export: not a valid identifier: %s", strings.Join(bad, ", "))
	}
	return nil
}

func builtinUnset(cmd *Command, ctx *ExecCtx) error {
	args := cmd.Args()
	if len(args) != 1 {
		return fmt.Errorf("usage: unset KEY")
	}
	return os.Unsetenv(args[0].Value)
}

func builtinEnv(cmd *Command, ctx *ExecCtx) error {
	for _, e := range os.Environ() {
		fmt.Fprintln(ctx.Out, e)
	}
	return nil
}

func builtinCd(cmd *Command, ctx *ExecCtx) error {
	args := cmd.Args()

	var dir string
	switch len(args) {
	case 0:
		dir = homeDir()
	case 1:
		if args[0].Value == "-" {
			dir = os.Getenv("OLDPWD")
		} else {
			dir = args[0].Value
		}
	default:
		return fmt.Errorf("usage: cd [dir]")
	}
	cwd, _ := os.Getwd()
	os.Setenv("OLDPWD", cwd)
	return os.Chdir(dir)
}

func builtinClear(cmd *Command, ctx *ExecCtx) error {
	fmt.Fprint(ctx.Out, "\033[H\033[2J")
	return nil
}

func builtinExec(cmd *Command, ctx *ExecCtx) error {
	args := cmd.Args()
	if len(args) == 0 {
		return fmt.Errorf("usage: exec command [args...]")
	}
	bin, err := exec.LookPath(args[0].Value)
	if err != nil {
		return err
	}
	argv := tokenValues(args)
	if ctx.RestoreTerm != nil {
		ctx.RestoreTerm()
	}
	return syscall.Exec(bin, argv, os.Environ())
}

func builtinEcho(cmd *Command, ctx *ExecCtx) error {
	fmt.Fprintln(ctx.Out, strings.Join(tokenValues(cmd.Args()), " "))
	return nil
}

func builtinTitle(cmd *Command, ctx *ExecCtx) error {
	args := cmd.Args()
	if len(args) == 0 {
		return fmt.Errorf("usage: title TEXT...")
	}
	title := sanitizeTitle(strings.Join(tokenValues(args), " "))
	fmt.Fprintf(ctx.Out, "\033]0;%s\007", title)
	return nil
}

func builtinExit(cmd *Command, _ctx *ExecCtx) error {
	if len(cmd.Args()) > 1 {
		return fmt.Errorf("usage: exit [int]")
	}
	if len(cmd.Args()) == 1 {
		code, e := strconv.Atoi(cmd.Args()[0].Value)
		if e != nil {
			return e
		}
		os.Exit(code)
	}
	os.Exit(0)
	return nil
}

// sanitizeTitle drops control characters (C0, DEL and C1) so title text can't
// end the OSC sequence early or smuggle in other terminal escapes.
func sanitizeTitle(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return -1
		}
		return r
	}, s)
}
