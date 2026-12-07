package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
)

type Executable interface {
	Exec(ctx *ExecCtx) error
}

type Command struct {
	Tokens    []Token
	Line      string
	Redirects []Redirect
	// Env holds the command's NAME=value prefix assignments. A command
	// with Env but no Tokens is an assignment-only line.
	Env []string
}

// newCommand builds a Command from one pipeline stage's tokens, moving its
// leading prefix assignments into Env.
func newCommand(tokens []Token, line string) *Command {
	c := &Command{Line: line}
	i := 0
	for ; i < len(tokens) && tokens[i].Kind == TokenAssign; i++ {
		c.Env = append(c.Env, tokens[i].Value)
	}
	c.Tokens = tokens[i:]
	return c
}

// setEnv sets each NAME=value of env in the process environment.
func setEnv(env []string) error {
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		if err := os.Setenv(k, v); err != nil {
			return err
		}
	}
	return nil
}

// applyEnv sets env in the process environment and returns a function that
// puts back the values it replaced. Builtins and JS commands, which run
// inside gish, see prefix assignments this way.
func applyEnv(env []string) func() {
	type saved struct {
		key, val string
		ok       bool
	}
	var prev []saved
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		old, ok := os.LookupEnv(k)
		prev = append(prev, saved{k, old, ok})
		os.Setenv(k, v) //nolint:errcheck
	}
	return func() {
		for i := len(prev) - 1; i >= 0; i-- {
			if prev[i].ok {
				os.Setenv(prev[i].key, prev[i].val) //nolint:errcheck
			} else {
				os.Unsetenv(prev[i].key) //nolint:errcheck
			}
		}
	}
}

// envValue returns the last value env gives key.
func envValue(env []string, key string) (string, bool) {
	for i := len(env) - 1; i >= 0; i-- {
		if k, v, _ := strings.Cut(env[i], "="); k == key {
			return v, true
		}
	}
	return "", false
}

// lookPathIn finds name in the directories of path, like exec.LookPath does
// with $PATH. Relative directories are skipped, as exec.LookPath refuses
// matches in them.
func lookPathIn(name, path string) (string, error) {
	if strings.ContainsAny(name, `/\`) {
		return name, nil
	}
	for _, dir := range filepath.SplitList(path) {
		if !filepath.IsAbs(dir) {
			continue
		}
		if p, err := exec.LookPath(filepath.Join(dir, name)); err == nil {
			return p, nil
		}
	}
	return "", &exec.Error{Name: name, Err: exec.ErrNotFound}
}

// externalCmd creates the exec.Cmd for an external command. With prefix
// assignments (or a pipeline's environment snapshot in ctx.Environ) it
// gets an explicit environment, and a PATH among the assignments is used
// to find the program.
func (c *Command) externalCmd(ctx *ExecCtx) (*exec.Cmd, error) {
	args := tokenValues(c.Args())
	if len(c.Env) == 0 && ctx.Environ == nil {
		return exec.Command(c.Name(), args...), nil
	}
	base := ctx.Environ
	if base == nil {
		base = os.Environ()
	}
	// exec uses the last value of a duplicated key, so the assignments
	// override the inherited values.
	env := append(slices.Clone(base), c.Env...)
	name := c.Name()
	if path, ok := envValue(c.Env, "PATH"); ok {
		bin, err := lookPathIn(name, path)
		if err != nil {
			return nil, err
		}
		cmd := exec.Command(bin, args...)
		cmd.Args[0] = name
		cmd.Env = env
		return cmd, nil
	}
	cmd := exec.Command(name, args...)
	cmd.Env = env
	return cmd, nil
}

func (cmd *Command) Args() []Token {
	if len(cmd.Tokens) < 2 {
		return nil
	}
	return cmd.Tokens[1:]
}

func (cmd *Command) Name() string {
	if len(cmd.Tokens) == 0 {
		return ""
	}
	return cmd.Tokens[0].Value
}

// Start launches the command and returns two functions:
//
//   - wait blocks until the command finishes and returns its result
//   - kill terminates a still-running command; it is a no-op for builtins
//     (their goroutines cannot be interrupted) and for stages that have
//     already finished
func (c *Command) Start(ctx *ExecCtx) (wait func() error, kill func()) {
	rctx, closeFiles, err := applyRedirects(ctx, c.Redirects)
	if err != nil {
		return func() error { return err }, func() {}
	}
	wait, kill = c.start(rctx)
	inner := wait
	return func() error {
		defer closeFiles()
		return inner()
	}, kill
}

func (c *Command) start(ctx *ExecCtx) (wait func() error, kill func()) {
	if len(c.Tokens) == 0 {
		// Assignments alone in a pipeline stage affect nothing, as in
		// bash, where each stage runs in a subshell.
		return func() error { return nil }, func() {}
	}
	if fn, ok := Builtins[c.Name()]; ok {
		// Pipeline.Exec has applied this stage's assignments.
		done := make(chan error, 1)
		go func() { done <- fn(c, ctx) }()
		return func() error { return <-done }, func() {}
	}

	cmd, err := c.externalCmd(ctx)
	if err != nil {
		return func() error { return err }, func() {}
	}
	leader := ctx.Pgid != nil && *ctx.Pgid == 0
	if ctx.Pgid != nil {
		var tty *os.File
		if leader {
			tty = ctx.TTY
		}
		setProcessGroup(cmd, *ctx.Pgid, tty)
	} else {
		setProcessGroup(cmd, 0, nil)
	}
	clearCmd := SetCurrentCmd(cmd)

	cmd.Stdin = ctx.In
	cmd.Stdout = ctx.Out
	cmd.Stderr = ctx.ErrOut
	if err := cmd.Start(); err != nil {
		clearCmd()
		return func() error { return err }, func() {}
	}
	if leader {
		*ctx.Pgid = cmd.Process.Pid
	}
	var stopped atomic.Bool
	watchStop(cmd.Process.Pid, func() {
		stopped.Store(true)
		if ctx.OnStop != nil {
			ctx.OnStop()
		}
		killProcessGroup(cmd)
	})
	return func() error {
			defer clearCmd()
			err := cmd.Wait()
			if stopped.Load() {
				return errStopped
			}
			return err
		}, func() {
			// Kills the whole process group, not just cmd's own pid: a
			// stage like "sh -c '...'" may fork children that inherit
			// this stage's pipe fds, and killing only the shell leaves
			// them running and holding those fds open.
			killProcessGroup(cmd)
		}
}

// watchStop calls onStop if the child pid stops (e.g. Ctrl+Z). It returns
// when the child exits or stops, or if stops can't be detected.
func watchStop(pid int, onStop func()) {
	go func() {
		for {
			stopped, err := childStopped(pid)
			if err == syscall.EINTR {
				continue
			}
			if stopped {
				onStop()
			}
			return
		}
	}()
}

func (c *Command) Exec(ctx *ExecCtx) error {
	ctx, closeFiles, err := applyRedirects(ctx, c.Redirects)
	if err != nil {
		return err
	}
	defer closeFiles()
	if len(c.Tokens) == 0 {
		// An assignment-only line sets the variables in the shell. gish
		// has no unexported variables, so they are exported, like set.
		return setEnv(c.Env)
	}
	if fn, ok := Builtins[c.Name()]; ok {
		restore := applyEnv(c.Env)
		defer restore()
		return fn(c, ctx)
	}
	if ctx.RestoreTerm != nil {
		reenter := ctx.RestoreTerm()
		defer reenter()
	}

	// Run like a one-stage pipeline: in a process group of its own that
	// holds the foreground when stdin is a terminal, so a Ctrl+Z is seen by
	// the stop watcher rather than suspending gish along with the child.
	sys := ctx
	if ctx.SystemIO != nil {
		sys = ctx.SystemIO
	}
	var pgid int
	tty := terminalFile(sys.In)
	defer func() {
		if pgid != 0 && tty != nil {
			reclaimTerminal(tty)
		}
	}()
	wait, _ := c.Start(&ExecCtx{In: sys.In, Out: sys.Out, ErrOut: sys.ErrOut, Pgid: &pgid, TTY: tty})
	return wait()
}

// terminalFile returns r as an *os.File if it is a terminal, else nil.
func terminalFile(r io.Reader) *os.File {
	if f, ok := r.(*os.File); ok && isTerminal(f) {
		return f
	}
	return nil
}

// errStopped is returned for a command that was stopped (Ctrl+Z). gish has
// no job control, so a stopped command is killed rather than left behind
// with nothing able to resume it.
var errStopped = errors.New("stopped (suspending is not supported, killed)")

type Pipeline struct {
	Stages   []*Command
	MergeErr []bool
}

// pipelineStageError identifies which pipeline stage failed. It unwraps to
// the stage's own error, so exitCode() still extracts the process exit code
// (via errors.As) for $?.
type pipelineStageError struct {
	stage   int
	command string
	cause   error
}

func (e *pipelineStageError) Error() string {
	return fmt.Sprintf("pipeline stage %d (%s): %v", e.stage, e.command, e.cause)
}

func (e *pipelineStageError) Unwrap() error {
	return e.cause
}

type pipelineStage struct {
	wait func() error
	kill func()
}

func (p *Pipeline) Exec(ctx *ExecCtx) error {
	if ctx.RestoreTerm != nil {
		reenter := ctx.RestoreTerm()
		defer reenter()
	}

	// Resolve the real endpoints a stage should connect to when it isn't
	// piped to another stage. ctx.In/Out may be wrapped (e.g. the raw-mode
	// REPL's term.Terminal, which isn't an *os.File) so that Read/Write go
	// through terminal bookkeeping; a child process needs the actual fd
	// behind it — e.g. so isatty() still succeeds and pagers like less
	// still page — which is what ctx.SystemIO holds.
	sysIn, sysOut, sysErrOut := ctx.In, ctx.Out, ctx.ErrOut
	if ctx.SystemIO != nil {
		sysIn, sysOut, sysErrOut = ctx.SystemIO.In, ctx.SystemIO.Out, ctx.SystemIO.ErrOut
	}

	// All external stages join one process group, led by the first. When
	// stdin is a terminal that group is made the foreground group, so
	// interactive stages (fzf, less, ...) may use the tty without being
	// stopped by SIGTTIN/SIGTTOU, and Ctrl+C reaches the whole pipeline.
	// Take the terminal back for gish once every stage has finished.
	var pgid int
	tty := terminalFile(sysIn)
	defer func() {
		if pgid != 0 && tty != nil {
			reclaimTerminal(tty)
		}
	}()

	// Builtin stages run inside gish, so their prefix assignments go into
	// the process environment for the whole pipeline. External stages
	// then start from a snapshot taken before that, plus their own.
	var environ []string
	for _, c := range p.Stages {
		if _, ok := Builtins[c.Name()]; ok && len(c.Env) > 0 {
			if environ == nil {
				environ = os.Environ()
			}
			restore := applyEnv(c.Env)
			defer restore()
		}
	}

	stages := make([]pipelineStage, len(p.Stages))
	var (
		mu     sync.Mutex
		alive  = make([]bool, len(stages))
		killed = make([]bool, len(stages))
	)
	for i := range alive {
		alive[i] = true
	}
	var nextIn io.Reader = sysIn
	var prevPR *os.File // read end of the previous pipe — this stage's stdin
	for i, cmd := range p.Stages {
		localCtx := &ExecCtx{
			In:      nextIn,
			ErrOut:  sysErrOut,
			Pgid:    &pgid,
			TTY:     tty,
			Environ: environ,
			// A stopped stage gets its whole group killed, which makes
			// its siblings die too. Mark them as collateral first so
			// they can't report "killed" ahead of the stop itself, and
			// take every stage out of the running so a sibling's
			// collateral failure can't mark the stopped stage as killed.
			OnStop: func() {
				mu.Lock()
				defer mu.Unlock()
				for j := range alive {
					if alive[j] && j != i {
						killed[j] = true
					}
					alive[j] = false
				}
			},
		}
		var pr, pw *os.File
		if i == len(p.Stages)-1 {
			localCtx.Out = sysOut
		} else {
			var err error
			pr, pw, err = os.Pipe()
			if err != nil {
				return fmt.Errorf("unable to create pipe: %v", err)
			}
			localCtx.Out = pw
			// if merging err+out assign to the same writer
			if len(p.MergeErr) > i && p.MergeErr[i] {
				localCtx.ErrOut = pw
			}
			nextIn = pr
		}

		wait, kill := cmd.Start(localCtx)
		if pw != nil || prevPR != nil {
			// Close the pipe ends the parent still holds once the
			// stage that owns them finishes: pw (this stage's stdout)
			// so the next stage receives EOF, and prevPR (this stage's
			// stdin) so the read end of the previous pipe isn't held
			// open for the rest of the session. (Capture wait in inner
			// first — the closure must not refer to itself.)
			closers := make([]io.Closer, 0, 2)
			if pw != nil {
				closers = append(closers, pw)
			}
			if prevPR != nil {
				closers = append(closers, prevPR)
			}
			inner := wait
			wait = func() error {
				err := inner()
				for _, c := range closers {
					c.Close() //nolint:errcheck
				}
				return err
			}
		}
		prevPR = pr
		stages[i] = pipelineStage{wait: wait, kill: kill}
	}

	// All stages run concurrently (required — the pipe buffer is finite).
	// The first failure kills every still-running stage, so the pipeline
	// doesn't drain on a failed early stage and a stage blocked on input
	// (e.g. `cat | badcmd`, where `cat` waits for the terminal) can't
	// hold the pipeline open. Builtin stages can't be killed — their
	// goroutines aren't interruptible — but they exit on EOF once the
	// stage feeding them dies.
	errs := make([]error, len(stages))
	done := make(chan int, len(stages))
	for i := range stages {
		go func(i int) {
			errs[i] = stages[i].wait()
			mu.Lock()
			alive[i] = false
			if errs[i] != nil {
				for j := range alive {
					if alive[j] {
						alive[j] = false
						killed[j] = true
						stages[j].kill()
					}
				}
			}
			mu.Unlock()
			done <- i
		}(i)
	}
	for range stages {
		<-done
	}

	// Surface every stage that failed on its own. Stages we killed after
	// the first failure only report "killed" as a consequence of that
	// failure — including them would add noise and would skew $? (a
	// signal-killed process reports exit code -1).
	var failed []error
	for i, err := range errs {
		if err == nil || killed[i] {
			continue
		}
		failed = append(failed, &pipelineStageError{
			stage:   i,
			command: p.Stages[i].Name(),
			cause:   err,
		})
	}
	if len(failed) == 0 {
		return nil
	}
	if len(failed) == 1 {
		return failed[0]
	}
	return errors.Join(failed...)
}
