package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestTokenizeAssignments(t *testing.T) {
	A, W := TokenAssign, TokenWord
	cases := []struct {
		in        string
		wantKinds []TokenKind
		wantVals  []string
	}{
		{"FOO=bar cmd", []TokenKind{A, W}, []string{"FOO=bar", "cmd"}},
		{"X=1 Y=2", []TokenKind{A, A}, []string{"X=1", "Y=2"}},
		{"_x9=1", []TokenKind{A}, []string{"_x9=1"}},
		{"FOO= cmd", []TokenKind{A, W}, []string{"FOO=", "cmd"}},
		{"FOO=a=b", []TokenKind{A}, []string{"FOO=a=b"}},
		{`FOO="a b" cmd`, []TokenKind{A, W}, []string{"FOO=a b", "cmd"}},
		{`FOO='$x' cmd`, []TokenKind{A, W}, []string{"FOO=$x", "cmd"}},
		{"A=1 B=2 cmd C=3", []TokenKind{A, A, W, W}, []string{"A=1", "B=2", "cmd", "C=3"}},
		// Not assignments: argument position, quoted or escaped name or
		// '=', invalid names.
		{"cmd FOO=bar", []TokenKind{W, W}, []string{"cmd", "FOO=bar"}},
		{"'FOO=bar' cmd", []TokenKind{TokenSingleQuoted, W}, []string{"FOO=bar", "cmd"}},
		{`"FOO=bar" cmd`, []TokenKind{TokenDoubleQuoted, W}, []string{"FOO=bar", "cmd"}},
		{`'FOO'=bar cmd`, []TokenKind{W, W}, []string{"FOO=bar", "cmd"}},
		{`FOO"="bar cmd`, []TokenKind{W, W}, []string{"FOO=bar", "cmd"}},
		{`F\OO=bar`, []TokenKind{W}, []string{"FOO=bar"}},
		{`FOO\=bar`, []TokenKind{W}, []string{"FOO=bar"}},
		{"1A=b", []TokenKind{W}, []string{"1A=b"}},
		{"=b", []TokenKind{W}, []string{"=b"}},
		{"A-B=c", []TokenKind{W}, []string{"A-B=c"}},
		// Each command of a line has its own prefix.
		{"a | B=1 c", []TokenKind{W, TokenPipe, A, W}, []string{"a", "|", "B=1", "c"}},
		{"a && B=1 c; D=2", []TokenKind{W, TokenAnd, A, W, TokenSemi, A}, []string{"a", "&&", "B=1", "c", ";", "D=2"}},
		// export's arguments are words (the builtin parses them).
		{"export A=1 B", []TokenKind{W, W, W}, []string{"export", "A=1", "B"}},
	}
	for _, c := range cases {
		got := mustTokenize(t, c.in)
		kinds := make([]TokenKind, len(got))
		for i, tok := range got {
			kinds[i] = tok.Kind
		}
		if !slices.Equal(kinds, c.wantKinds) || !slices.Equal(tokenValues(got), c.wantVals) {
			t.Errorf("tokenize(%q) = %v %q, want %v %q", c.in, kinds, tokenValues(got), c.wantKinds, c.wantVals)
		}
	}
}

func TestTokenizeExportSubstNotSplit(t *testing.T) {
	got := mustTokenize(t, "export A=$(x) $(y) B$(z)")
	quoted := []bool{}
	for _, tok := range got[1:] {
		for _, s := range tok.Substs {
			quoted = append(quoted, s.Quoted)
		}
	}
	// Only the NAME=value argument is exempt from splitting.
	if want := []bool{true, false, false}; !slices.Equal(quoted, want) {
		t.Errorf("Quoted = %v, want %v", quoted, want)
	}
}

func TestParseTokensAssignments(t *testing.T) {
	exe, _, err := parseTokens(mustTokenize(t, "A=1 B=2 cmd x"), "A=1 B=2 cmd x")
	if err != nil {
		t.Fatal(err)
	}
	c := exe.(*Command)
	if !slices.Equal(c.Env, []string{"A=1", "B=2"}) || c.Name() != "cmd" || len(c.Args()) != 1 {
		t.Errorf("got Env %q, name %q, args %v", c.Env, c.Name(), c.Args())
	}

	exe, _, _ = parseTokens(mustTokenize(t, "A=1 x | B=2 y"), "")
	p := exe.(*Pipeline)
	if !slices.Equal(p.Stages[0].Env, []string{"A=1"}) || !slices.Equal(p.Stages[1].Env, []string{"B=2"}) {
		t.Errorf("stage envs = %q, %q", p.Stages[0].Env, p.Stages[1].Env)
	}

	exe, _, _ = parseTokens(mustTokenize(t, "A=1"), "A=1")
	if c := exe.(*Command); len(c.Tokens) != 0 || !slices.Equal(c.Env, []string{"A=1"}) {
		t.Errorf("assignment-only: tokens %v env %q", c.Tokens, c.Env)
	}
}

func TestExecLineAssignments(t *testing.T) {
	requiresSh(t)
	isolateGlobals(t)
	historyFile = filepath.Join(t.TempDir(), "h")
	t.Setenv("GISH_ASSIGN_B", "bee")
	os.Unsetenv("GISH_ASSIGN_A")
	defer os.Unsetenv("GISH_ASSIGN_A")
	setAlias("gishassignalias", `sh -c 'echo "alias:$GISH_ASSIGN_A"'`)
	defer unsetAlias("gishassignalias")

	cases := []struct {
		line string
		want string
	}{
		{`GISH_ASSIGN_A=1 sh -c 'echo $GISH_ASSIGN_A'`, "1\n"},
		{`GISH_ASSIGN_A=1 GISH_ASSIGN_B=2 sh -c 'echo $GISH_ASSIGN_A $GISH_ASSIGN_B'`, "1 2\n"},
		{`GISH_ASSIGN_A="a  b" sh -c 'echo "[$GISH_ASSIGN_A]"'`, "[a  b]\n"},
		{`GISH_ASSIGN_A=$GISH_ASSIGN_B-x sh -c 'echo $GISH_ASSIGN_A'`, "bee-x\n"},
		{`GISH_ASSIGN_A='$GISH_ASSIGN_B' sh -c 'echo "$GISH_ASSIGN_A"'`, "$GISH_ASSIGN_B\n"},
		{`GISH_ASSIGN_A=$(echo 'a  b') sh -c 'echo "[$GISH_ASSIGN_A]"'`, "[a  b]\n"},
		{`GISH_ASSIGN_A="$(echo x)y" sh -c 'echo "[$GISH_ASSIGN_A]"'`, "[xy]\n"},
		// Not in the shell afterwards.
		{`GISH_ASSIGN_A=1 sh -c true; echo "[$GISH_ASSIGN_A]"`, "[]\n"},
		// Each pipeline stage gets its own.
		{`echo x | GISH_ASSIGN_A=p sh -c 'cat; echo $GISH_ASSIGN_A'`, "x\np\n"},
		{`GISH_ASSIGN_A=p sh -c 'echo $GISH_ASSIGN_A' | sh -c 'cat; echo "[$GISH_ASSIGN_A]"'`, "p\n[]\n"},
		{`GISH_ASSIGN_A=1 | sh -c 'echo "[$GISH_ASSIGN_A]"'`, "[]\n"},
		// Aliases expand after a prefix.
		{"GISH_ASSIGN_A=al gishassignalias", "alias:al\n"},
		// Words that look like assignments but aren't.
		{"echo GISH_ASSIGN_A=1", "GISH_ASSIGN_A=1\n"},
		// Builtins see them while they run.
		{"GISH_ASSIGN_A=tmp env | grep ^GISH_ASSIGN_A=", "GISH_ASSIGN_A=tmp\n"},
		{"GISH_ASSIGN_A=tmp env | sh -c 'grep ^GISH_ASSIGN_A=; echo \"[$GISH_ASSIGN_A]\"'", "GISH_ASSIGN_A=tmp\n[]\n"},
		// The command's arguments are expanded before the assignment.
		{"GISH_ASSIGN_A=tmp echo [$GISH_ASSIGN_A]", "[]\n"},
	}
	for _, c := range cases {
		out, errOut := runLine(t, c.line)
		if out != c.want {
			t.Errorf("execLine(%q) = %q (stderr %q), want %q", c.line, out, errOut, c.want)
		}
		if v, ok := os.LookupEnv("GISH_ASSIGN_A"); ok {
			t.Errorf("execLine(%q) left GISH_ASSIGN_A=%q in the shell", c.line, v)
			os.Unsetenv("GISH_ASSIGN_A")
		}
		if v := os.Getenv("GISH_ASSIGN_B"); v != "bee" {
			t.Errorf("execLine(%q) changed GISH_ASSIGN_B to %q", c.line, v)
			os.Setenv("GISH_ASSIGN_B", "bee")
		}
	}
}

func TestExecLineAssignmentBuiltinTemporary(t *testing.T) {
	isolateGlobals(t)
	historyFile = filepath.Join(t.TempDir(), "h")
	t.Setenv("GISH_ASSIGN_C", "orig")
	var buf bytes.Buffer
	ctx := testCtx(&buf)
	execLine("GISH_ASSIGN_C=tmp env", ctx)
	if !bytes.Contains(buf.Bytes(), []byte("GISH_ASSIGN_C=tmp\n")) {
		t.Errorf("env did not see the assignment")
	}
	if got := os.Getenv("GISH_ASSIGN_C"); got != "orig" {
		t.Errorf("GISH_ASSIGN_C = %q after the builtin, want orig", got)
	}
}

func TestExecLineAssignmentOnly(t *testing.T) {
	isolateGlobals(t)
	historyFile = filepath.Join(t.TempDir(), "h")
	defer os.Unsetenv("GISH_ASSIGN_D")
	defer os.Unsetenv("GISH_ASSIGN_E")
	t.Setenv("GISH_ASSIGN_F", "f")

	out, errOut := runLine(t, `GISH_ASSIGN_D=1 GISH_ASSIGN_E="x  $GISH_ASSIGN_F $(echo y)"`)
	if out != "" || errOut != "" {
		t.Errorf("out=%q err=%q", out, errOut)
	}
	if got := os.Getenv("GISH_ASSIGN_D"); got != "1" {
		t.Errorf("GISH_ASSIGN_D = %q", got)
	}
	if got := os.Getenv("GISH_ASSIGN_E"); got != "x  f y" {
		t.Errorf("GISH_ASSIGN_E = %q", got)
	}
	if out, _ := runLine(t, "echo $GISH_ASSIGN_D"); out != "1\n" {
		t.Errorf("later line sees %q", out)
	}

	// A quoted one is a command name.
	_, errOut = runLine(t, "'GISH_ASSIGN_G=1'")
	if _, ok := os.LookupEnv("GISH_ASSIGN_G"); ok || errOut == "" {
		t.Errorf("quoted assignment ran as one (err %q)", errOut)
	}
}

func TestExecLineAssignmentPathLookup(t *testing.T) {
	requiresSh(t)
	isolateGlobals(t)
	historyFile = filepath.Join(t.TempDir(), "h")
	dir := t.TempDir()
	script := filepath.Join(dir, "gish-path-probe")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho probe \"$0\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	origPath := os.Getenv("PATH")

	out, errOut := runLine(t, "PATH='"+dir+"' gish-path-probe")
	if out != "probe "+script+"\n" {
		t.Errorf("PATH prefix lookup: out=%q err=%q", out, errOut)
	}
	if os.Getenv("PATH") != origPath {
		t.Errorf("PATH changed in the shell")
	}

	// Without the prefix it isn't found.
	if out, errOut := runLine(t, "gish-path-probe"); out != "" || errOut == "" {
		t.Errorf("without prefix: out=%q err=%q", out, errOut)
	}
	// A PATH without the program reports it missing.
	if out, errOut := runLine(t, "PATH=/nonexistent gish-path-probe"); out != "" || errOut == "" {
		t.Errorf("missing: out=%q err=%q", out, errOut)
	}
	// Extending PATH keeps the existing entries usable.
	if out, errOut := runLine(t, `PATH="`+dir+`:$PATH" sh -c 'gish-path-probe'`); out != "probe "+script+"\n" {
		t.Errorf("extended PATH: out=%q err=%q", out, errOut)
	}
}

func TestLookPathIn(t *testing.T) {
	requiresSh(t)
	dir := t.TempDir()
	exe := filepath.Join(dir, "prog")
	os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755)
	os.WriteFile(filepath.Join(dir, "data"), nil, 0o644)

	if got, err := lookPathIn("prog", "/nonexistent:"+dir); err != nil || got != exe {
		t.Errorf("lookPathIn(prog) = %q, %v", got, err)
	}
	if _, err := lookPathIn("data", dir); err == nil {
		t.Errorf("non-executable file found")
	}
	if _, err := lookPathIn("prog", "relative:"); err == nil {
		t.Errorf("relative PATH entries should be skipped")
	}
	if got, _ := lookPathIn("./x", ""); got != "./x" {
		t.Errorf("a name with a slash is used as is, got %q", got)
	}
}

func TestBuiltinExport(t *testing.T) {
	defer os.Unsetenv("GISH_EXPORT_A")
	defer os.Unsetenv("GISH_EXPORT_B")
	os.Unsetenv("GISH_EXPORT_C")

	var buf bytes.Buffer
	err := builtinExport(testCmd(words("GISH_EXPORT_A=1", "GISH_EXPORT_B=x=y", "GISH_EXPORT_C")), testCtx(&buf))
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("GISH_EXPORT_A") != "1" || os.Getenv("GISH_EXPORT_B") != "x=y" {
		t.Errorf("A=%q B=%q", os.Getenv("GISH_EXPORT_A"), os.Getenv("GISH_EXPORT_B"))
	}
	if _, ok := os.LookupEnv("GISH_EXPORT_C"); ok {
		t.Errorf("bare NAME should not create the variable")
	}

	if err := builtinExport(testCmd(words("1BAD=x", "GISH_EXPORT_A=2", "-p")), testCtx(&buf)); err == nil {
		t.Errorf("expected an error for invalid identifiers")
	}
	if os.Getenv("GISH_EXPORT_A") != "2" {
		t.Errorf("valid arguments should still be set")
	}

	buf.Reset()
	if err := builtinExport(testCmd(nil), testCtx(&buf)); err != nil || !bytes.Contains(buf.Bytes(), []byte("GISH_EXPORT_A=2\n")) {
		t.Errorf("export with no args should list the environment: %v", err)
	}
}

func TestExecLineExport(t *testing.T) {
	isolateGlobals(t)
	historyFile = filepath.Join(t.TempDir(), "h")
	defer os.Unsetenv("GISH_EXPORT_D")
	defer os.Unsetenv("GISH_EXPORT_E")
	out, errOut := runLine(t, `export GISH_EXPORT_D=$(echo 'a  b') GISH_EXPORT_E="q r"; echo "[$GISH_EXPORT_D] [$GISH_EXPORT_E]"`)
	if out != "[a  b] [q r]\n" {
		t.Errorf("out=%q err=%q", out, errOut)
	}
}
