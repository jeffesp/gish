package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestTokenizeSubsts(t *testing.T) {
	sub := func(start, end int, cmd string, quoted bool) CmdSubst {
		return CmdSubst{Start: start, End: end, Cmd: cmd, Quoted: quoted}
	}
	cases := []struct {
		name   string
		input  string
		want   []Token // Substs compared too
		hasErr bool
	}{
		{"unquoted", "echo $(date)", []Token{
			{Kind: TokenWord, Value: "echo"},
			{Kind: TokenWord, Value: "$(date)", Substs: []CmdSubst{sub(0, 7, "date", false)}},
		}, false},
		{"operators inside stay in the word", "echo $(a | b; c && d || e > f < g |& h)", []Token{
			{Kind: TokenWord, Value: "echo"},
			{Kind: TokenWord, Value: "$(a | b; c && d || e > f < g |& h)", Substs: []CmdSubst{sub(0, 34, "a | b; c && d || e > f < g |& h", false)}},
		}, false},
		{"embedded in a word", "a$(b)c", []Token{
			{Kind: TokenWord, Value: "a$(b)c", Substs: []CmdSubst{sub(1, 5, "b", false)}},
		}, false},
		{"two in one word", "$(a)-$(b)", []Token{
			{Kind: TokenWord, Value: "$(a)-$(b)", Substs: []CmdSubst{sub(0, 4, "a", false), sub(5, 9, "b", false)}},
		}, false},
		{"in double quotes", `"Bearer $(tok)"`, []Token{
			{Kind: TokenDoubleQuoted, Value: "Bearer $(tok)", Substs: []CmdSubst{sub(7, 13, "tok", true)}},
		}, false},
		{"quotes inside, in double quotes", `"$(echo "a)b" 'c)')"`, []Token{
			{Kind: TokenDoubleQuoted, Value: `$(echo "a)b" 'c)')`, Substs: []CmdSubst{sub(0, 18, `echo "a)b" 'c)'`, true)}},
		}, false},
		{"nested", "$(echo $(echo a) b)", []Token{
			{Kind: TokenWord, Value: "$(echo $(echo a) b)", Substs: []CmdSubst{sub(0, 19, "echo $(echo a) b", false)}},
		}, false},
		{"nested inside quotes inside", `$(echo "$(echo ")")")`, []Token{
			{Kind: TokenWord, Value: `$(echo "$(echo ")")")`, Substs: []CmdSubst{sub(0, 21, `echo "$(echo ")")"`, false)}},
		}, false},
		{"parens nest", "$(echo (a) b)", []Token{
			{Kind: TokenWord, Value: "$(echo (a) b)", Substs: []CmdSubst{sub(0, 13, "echo (a) b", false)}},
		}, false},
		{"escaped paren inside", `$(echo \))`, []Token{
			{Kind: TokenWord, Value: `$(echo \))`, Substs: []CmdSubst{sub(0, 10, `echo \)`, false)}},
		}, false},
		{"newlines inside", "$(echo a\necho b\n)", []Token{
			{Kind: TokenWord, Value: "$(echo a\necho b\n)", Substs: []CmdSubst{sub(0, 17, "echo a\necho b\n", false)}},
		}, false},
		{"mixed quoting keeps per-substitution quoting", `X$(a)"$(b)"`, []Token{
			{Kind: TokenWord, Value: "X$(a)$(b)", Substs: []CmdSubst{sub(1, 5, "a", false), sub(5, 9, "b", true)}},
		}, false},
		{"single quotes are literal", "'$(date)'", []Token{
			{Kind: TokenSingleQuoted, Value: "$(date)"},
		}, false},
		{"escaped dollar", `\$(date)`, []Token{
			{Kind: TokenWord, Value: "$(date)", Escapes: []int{0}},
		}, false},
		{"escaped dollar in double quotes", `"\$(date)"`, []Token{
			{Kind: TokenDoubleQuoted, Value: "$(date)", Escapes: []int{0}},
		}, false},
		{"dollar without paren", "$ (a)", []Token{
			{Kind: TokenWord, Value: "$"}, {Kind: TokenWord, Value: "(a)"},
		}, false},
		{"unclosed", "echo $(date", nil, true},
		{"unclosed nested", "echo $(a $(b)", nil, true},
		{"unclosed quote inside", `echo $(echo "a)`, nil, true},
		{"unclosed single quote inside", `echo $(echo 'a)`, nil, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := tokenize(c.input)
			if c.hasErr {
				if err == nil {
					t.Errorf("tokenize(%q): expected error, got %v", c.input, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("tokenize(%q): %v", c.input, err)
			}
			if !tokensEqual(got, c.want) {
				t.Fatalf("tokenize(%q) = %+v, want %+v", c.input, got, c.want)
			}
			for i := range got {
				if !slices.Equal(got[i].Substs, c.want[i].Substs) {
					t.Errorf("tokenize(%q)[%d].Substs = %+v, want %+v", c.input, i, got[i].Substs, c.want[i].Substs)
				}
			}
		})
	}
}

func TestTokenizeUnclosedSubstError(t *testing.T) {
	if _, err := tokenize("echo $(date"); err != errUnclosedSubst {
		t.Errorf("err = %v, want errUnclosedSubst", err)
	}
}

func TestTokenizeNewlines(t *testing.T) {
	cases := []struct {
		in   string
		want []TokenKind
	}{
		{"a\nb", []TokenKind{TokenWord, TokenSemi, TokenWord}},
		{"\n\na\n\n", []TokenKind{TokenWord, TokenSemi}},
		{"a &&\nb", []TokenKind{TokenWord, TokenAnd, TokenWord}},
		{"a |\nb", []TokenKind{TokenWord, TokenPipe, TokenWord}},
		{"a;\nb", []TokenKind{TokenWord, TokenSemi, TokenWord}},
		{"'a\nb'", []TokenKind{TokenSingleQuoted}},
	}
	for _, c := range cases {
		got := mustTokenize(t, c.in)
		kinds := make([]TokenKind, len(got))
		for i, tok := range got {
			kinds[i] = tok.Kind
		}
		if !slices.Equal(kinds, c.want) {
			t.Errorf("tokenize(%q) kinds = %v, want %v", c.in, kinds, c.want)
		}
	}
}

func TestExecLineSubst(t *testing.T) {
	historyFile = filepath.Join(t.TempDir(), "h")
	t.Setenv("GISH_SUBST_VAR", "value")
	sink := filepath.Join(t.TempDir(), "sink") // portable stand-in for /dev/null
	setAlias("gishsubalias", "echo aliased")
	defer unsetAlias("gishsubalias")

	cases := []struct {
		line string
		want string
	}{
		{"echo $(echo hi)", "hi\n"},
		{"echo a$(echo b)c", "abc\n"},
		{`echo "[$(printf 'a\n\n\n')]"`, "[a]\n"},
		{`echo "[$(printf '\na\n')]"`, "[\na]\n"},
		{"echo $(printf 'a\\nb')", "a b\n"},
		// Word splitting: unquoted output splits, quoted output doesn't.
		{`printf '<%s>' $(echo 'a  b')`, "<a><b>"},
		{`printf '<%s>' "$(echo 'a  b')"`, "<a  b>"},
		{`printf '<%s>' x$(echo ' y z ')w`, "<x><y><z><w>"},
		{`printf '<%s>' x"$(echo ' y z ')"w`, "<x y z w>"},
		{`printf '<%s>' $(true) "$(true)" end`, "<><end>"},
		{`printf '<%s>' $(true)x`, "<x>"},
		// Not substituted.
		{"echo '$(echo no)'", "$(echo no)\n"},
		{`echo \$(echo no)`, "$(echo no)\n"},
		{`echo "\$(echo no)"`, "$(echo no)\n"},
		// The inner text is a full command line.
		{"echo $(echo a | tr a b)", "b\n"},
		{"echo $(echo a; echo b)", "a b\n"},
		{"echo $(false || echo rescued)", "rescued\n"},
		{"echo $(true && echo x > '" + sink + "'; echo y)", "y\n"},
		{`echo $(echo ')' "a;b")`, ") a;b\n"},
		{"echo $(echo $(echo nested))", "nested\n"},
		{`echo "$(echo "inner $(echo "deep")")"`, "inner deep\n"},
		{"echo $(gishsubalias)", "aliased\n"},
		{"echo $(echo $GISH_SUBST_VAR)", "value\n"},
		{"echo $(echo a\necho b)", "a b\n"},
		{"echo \"$(\n  echo a\n  echo b\n)\"", "a\nb\n"},
		// Output is not expanded again.
		{`echo $(echo '$GISH_SUBST_VAR')`, "$GISH_SUBST_VAR\n"},
		{`echo $(echo '~')`, "~\n"},
		// Pipes and redirects around a substitution still work.
		{"echo $(echo x) | tr x y", "y\n"},
		{"echo $(echo a) && echo $(echo b)", "a\nb\n"},
	}
	for _, c := range cases {
		out, errOut := runLine(t, c.line)
		if out != c.want {
			t.Errorf("execLine(%q) = %q (stderr %q), want %q", c.line, out, errOut, c.want)
		}
	}
}

func TestExecLineSubstNoGlob(t *testing.T) {
	historyFile = filepath.Join(t.TempDir(), "h")
	t.Chdir(t.TempDir())
	os.WriteFile("a.go", nil, 0o644)
	if out, _ := runLine(t, "echo $(echo '*.go')"); out != "*.go\n" {
		t.Errorf("unquoted output should not glob: %q", out)
	}
	if out, _ := runLine(t, "echo *.go"); out != "a.go\n" {
		t.Errorf("sanity: %q", out)
	}
}

func TestExecLineSubstSeesEarlierItems(t *testing.T) {
	historyFile = filepath.Join(t.TempDir(), "h")
	t.Chdir(t.TempDir())
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "marker.txt"), nil, 0o644)
	// The substitution runs after the cd, so its glob sees marker.txt. (Not
	// $(pwd): on Windows that resolves to Git's pwd.exe, which prints /c/... paths.)
	out, errOut := runLine(t, "cd '"+dir+"' && echo $(echo *.txt)")
	if out != "marker.txt\n" {
		t.Errorf("cd && echo $(echo *.txt) = %q (stderr %q), want marker.txt", out, errOut)
	}
}

func TestExecLineSubstIsolated(t *testing.T) {
	historyFile = filepath.Join(t.TempDir(), "h")
	t.Chdir(t.TempDir())
	before, _ := os.Getwd()
	os.Unsetenv("GISH_SUBST_LEAK")
	defer os.Unsetenv("GISH_SUBST_LEAK")

	out, errOut := runLine(t, "echo $(cd / && export GISH_SUBST_LEAK=1 && echo $GISH_SUBST_LEAK)")
	if out != "1\n" {
		t.Errorf("out = %q (stderr %q), want 1", out, errOut)
	}
	if after, _ := os.Getwd(); after != before {
		t.Errorf("cwd changed by $(cd): %q -> %q", before, after)
	}
	if v, ok := os.LookupEnv("GISH_SUBST_LEAK"); ok {
		t.Errorf("export inside $(...) leaked: %q", v)
	}
}

func TestExecLineSubstStderr(t *testing.T) {
	requiresSh(t)
	historyFile = filepath.Join(t.TempDir(), "h")
	out, errOut := runLine(t, `echo $(sh -c 'echo err >&2; echo out')`)
	if out != "out\n" || !strings.Contains(errOut, "err") {
		t.Errorf("out=%q err=%q, want stdout captured and stderr passed through", out, errOut)
	}
}

func TestExecLineSubstExitStatus(t *testing.T) {
	historyFile = filepath.Join(t.TempDir(), "h")
	sink := filepath.Join(t.TempDir(), "sink") // portable stand-in for /dev/null
	cases := []struct {
		line string
		want string
	}{
		// An assignment-only line takes the substitution's status.
		{"GISH_SUBST_X=$(false); echo $?", "1\n"},
		{"GISH_SUBST_X=$(true); echo $?", "0\n"},
		{"GISH_SUBST_X=$(true) GISH_SUBST_Y=$(false); echo $?", "1\n"},
		{"GISH_SUBST_X=$(false) GISH_SUBST_Y=$(true); echo $?", "0\n"},
		// Otherwise the command's own status counts.
		{"echo $(false) > '" + sink + "'; echo $?", "0\n"},
		{"true; echo x$(false) > '" + sink + "'; echo $?", "0\n"},
		// A line of only an empty substitution has its status.
		{"$(false); echo $?", "1\n"},
		{"$(true); echo $?", "0\n"},
		// $? later in the same command is still the previous command's.
		{"false; echo $(true) $?", "1\n"},
		// The inner command sees the outer $?.
		{"false; echo $(echo $?)", "1\n"},
		// && and || follow the command, not the substitution.
		{"echo $(false) > '" + sink + "' && echo ran", "ran\n"},
	}
	defer os.Unsetenv("GISH_SUBST_X")
	defer os.Unsetenv("GISH_SUBST_Y")
	for _, c := range cases {
		out, errOut := runLine(t, c.line)
		if out != c.want {
			t.Errorf("execLine(%q) = %q (stderr %q), want %q", c.line, out, errOut, c.want)
		}
	}
}

func TestExecLineSubstErrors(t *testing.T) {
	historyFile = filepath.Join(t.TempDir(), "h")
	cases := []struct {
		line    string
		wantErr string
	}{
		{"echo $(echo a", "unclosed command substitution"},
		{"echo $(echo a &&) after", "syntax error"},
		{"echo $(echo 'a) after", "unclosed quote"},
	}
	for _, c := range cases {
		out, errOut := runLine(t, c.line)
		if out != "" || !strings.Contains(errOut, c.wantErr) {
			t.Errorf("execLine(%q): out=%q err=%q, want no output and %q", c.line, out, errOut, c.wantErr)
		}
	}
}

func TestExecLineSubstRecursionLimit(t *testing.T) {
	historyFile = filepath.Join(t.TempDir(), "h")
	setAlias("gishsubloop", "echo $(gishsubloop)")
	defer unsetAlias("gishsubloop")
	out, errOut := runLine(t, "gishsubloop")
	if out != "" || !strings.Contains(errOut, "nested too deeply") {
		t.Errorf("out=%q err=%q, want a nesting error", out, errOut)
	}
	if substDepth != 0 {
		t.Errorf("substDepth = %d after the line, want 0", substDepth)
	}
}
