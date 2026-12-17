package main

import (
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"gish/internal/term"
)

func TestScanInput(t *testing.T) {
	tests := []struct {
		name   string
		in     string
		want   string // Joined; ignored when incomplete
		incomp bool
		wantCh string // Want, when incomplete
	}{
		// Complete single lines.
		{"empty", "", "", false, ""},
		{"plain", "echo hi", "echo hi", false, ""},
		{"closed quotes", `echo 'a' "b"`, `echo 'a' "b"`, false, ""},
		{"escaped trailing backslash", `echo a\\`, `echo a\\`, false, ""},
		{"escaped space at end", `echo a\ `, `echo a\ `, false, ""},
		{"backslash in single quotes at end", `echo 'a\'`, `echo 'a\'`, false, ""},
		{"escaped quote", `echo it\'s`, `echo it\'s`, false, ""},
		{"escaped dquote in dquotes", `echo "a\"b"`, `echo "a\"b"`, false, ""},
		{"quoted pipe at end", `echo '|'`, `echo '|'`, false, ""},
		{"escaped pipe at end", `echo \|`, `echo \|`, false, ""},
		{"trailing semicolon", "echo a;", "echo a;", false, ""},
		{"trailing background", "sleep 1 &", "sleep 1 &", false, ""},
		{"closed subst", "echo $(date)", "echo $(date)", false, ""},
		{"nested subst", "echo $(echo $(date))", "echo $(echo $(date))", false, ""},
		{"arith in subst", "echo $(( 1 + 2 ))", "echo $(( 1 + 2 ))", false, ""},
		{"subst in dquotes", `echo "x $(echo ")") y"`, `echo "x $(echo ")") y"`, false, ""},
		{"paren in quotes in subst", "echo $(echo ')')", "echo $(echo ')')", false, ""},
		{"top-level parens ignored", "echo (", "echo (", false, ""},
		{"lone close paren", "echo )", "echo )", false, ""},

		// Incomplete single lines.
		{"trailing backslash", `echo a \`, "", true, ""},
		{"only backslash", `\`, "", true, ""},
		{"open single", "echo 'abc", "", true, "'"},
		{"open double", `echo "abc`, "", true, `"`},
		{"escaped close dquote", `echo "abc\"`, "", true, `"`},
		{"backslash in open dquote", `echo "abc\`, "", true, `"`},
		{"open subst", "echo $(date", "", true, ")"},
		{"open nested subst", "echo $(a $(b)", "", true, ")"},
		{"open subst in dquotes", `echo "$(date`, "", true, ")"},
		{"open quote in subst", "echo $(echo 'a", "", true, "'"},
		{"trailing pipe", "ls |", "", true, ""},
		{"trailing pipe space", "ls |  ", "", true, ""},
		{"trailing merge pipe", "ls |&", "", true, ""},
		{"trailing and", "make &&", "", true, ""},
		{"trailing or", "make ||", "", true, ""},

		// Joining.
		{"backslash newline", "echo a \\\n  b", "echo a   b", false, ""},
		{"backslash newline mid-word", "ec\\\nho hi", "echo hi", false, ""},
		{"backslash newline then blank", "echo a \\\n", "echo a ", false, ""},
		{"chained continuations", "a \\\n b \\\n c", "a  b  c", false, ""},
		{"newline in single quotes", "echo 'a\nb'", "echo 'a\nb'", false, ""},
		{"backslash newline in single quotes kept", "echo 'a\\\nb'", "echo 'a\\\nb'", false, ""},
		{"newline in double quotes", "echo \"a\nb\"", "echo \"a\nb\"", false, ""},
		{"backslash newline in double quotes removed", "echo \"a\\\nb\"", `echo "ab"`, false, ""},
		{"after pipe", "ls |\ngrep x", "ls | grep x", false, ""},
		{"after and", "make &&\n\nmake install", "make &&  make install", false, ""},
		{"after or", "a ||\nb", "a || b", false, ""},
		{"pipe then blank line still open", "ls |\n", "", true, ""},
		{"subst across lines", "echo $(echo a\necho b)", "echo $(echo a; echo b)", false, ""},
		{"subst opening line", "echo $(\necho a\n)", "echo $( echo a; )", false, ""},
		{"subst after op", "echo $(ls |\nwc -l)", "echo $(ls | wc -l)", false, ""},
		{
			"motivating example",
			"node scripts/kratos-migrate-users.mjs \\\n     --query \"SELECT id, email, password \\\n       FROM users WHERE x\" \\\n     --dry-run",
			`node scripts/kratos-migrate-users.mjs      --query "SELECT id, email, password        FROM users WHERE x"      --dry-run`,
			false, "",
		},
		{"still open across lines", "echo 'a\nb", "", true, "'"},
		{"closed then backslash", "echo 'a\nb' \\", "", true, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := scanInput(tt.in)
			if got.Incomplete != tt.incomp {
				t.Fatalf("scanInput(%q).Incomplete = %v, want %v", tt.in, got.Incomplete, tt.incomp)
			}
			if tt.incomp {
				if got.Want != tt.wantCh {
					t.Errorf("scanInput(%q).Want = %q, want %q", tt.in, got.Want, tt.wantCh)
				}
				return
			}
			if got.Joined != tt.want {
				t.Errorf("scanInput(%q).Joined = %q, want %q", tt.in, got.Joined, tt.want)
			}
		})
	}
}

// TestScanInputJoinedTokens checks that joined commands still tokenize to the
// values bash would produce.
func TestScanInputJoinedTokens(t *testing.T) {
	tests := []struct {
		in   string
		want []string
	}{
		{"echo a \\\n  b", []string{"echo", "a", "b"}},
		{"echo 'a\nb'", []string{"echo", "a\nb"}},
		{"echo 'a\\\nb'", []string{"echo", "a\\\nb"}},
		{"echo \"a\nb\"", []string{"echo", "a\nb"}},
		{"echo \"a\\\nb\"", []string{"echo", "ab"}},
	}
	for _, tt := range tests {
		res := scanInput(tt.in)
		if res.Incomplete {
			t.Fatalf("scanInput(%q) incomplete", tt.in)
		}
		got := tokenValues(mustTokenize(t, res.Joined))
		if strings.Join(got, "|") != strings.Join(tt.want, "|") {
			t.Errorf("tokens of %q = %q, want %q", res.Joined, got, tt.want)
		}
	}
}

// lineFeeder returns a readLine func serving lines in order (io.EOF when
// they run out) and records the prompts it was called with.
func lineFeeder(lines ...string) (func(string) (string, error), *[]string) {
	var prompts []string
	return func(p string) (string, error) {
		prompts = append(prompts, p)
		if len(lines) == 0 {
			return "", io.EOF
		}
		l := lines[0]
		lines = lines[1:]
		return l, nil
	}, &prompts
}

func TestReadCommand(t *testing.T) {
	t.Setenv("GISH_PS2", "")
	os.Unsetenv("GISH_PS2")

	t.Run("single line", func(t *testing.T) {
		rl, prompts := lineFeeder("  echo hi  ", "next")
		cmd, n, err := readCommand(rl, "$ ")
		if err != nil || cmd != "echo hi" || n != 1 {
			t.Fatalf("got (%q, %d, %v), want (%q, 1, nil)", cmd, n, err, "echo hi")
		}
		if len(*prompts) != 1 || (*prompts)[0] != "$ " {
			t.Errorf("prompts = %q", *prompts)
		}
	})

	t.Run("continuation uses PS2", func(t *testing.T) {
		rl, prompts := lineFeeder(`echo "a`, "b", `c"`)
		cmd, n, err := readCommand(rl, "$ ")
		if err != nil || cmd != "echo \"a\nb\nc\"" || n != 3 {
			t.Fatalf("got (%q, %d, %v)", cmd, n, err)
		}
		want := []string{"$ ", "> ", "> "}
		if strings.Join(*prompts, ",") != strings.Join(want, ",") {
			t.Errorf("prompts = %q, want %q", *prompts, want)
		}
	})

	t.Run("custom PS2", func(t *testing.T) {
		t.Setenv("GISH_PS2", "... ")
		rl, prompts := lineFeeder("ls |", "wc")
		cmd, _, err := readCommand(rl, "$ ")
		if err != nil || cmd != "ls | wc" {
			t.Fatalf("got (%q, %v)", cmd, err)
		}
		if (*prompts)[1] != "... " {
			t.Errorf("continuation prompt = %q, want %q", (*prompts)[1], "... ")
		}
	})

	t.Run("EOF on first line", func(t *testing.T) {
		rl, _ := lineFeeder()
		if _, _, err := readCommand(rl, "$ "); err != io.EOF {
			t.Fatalf("err = %v, want io.EOF", err)
		}
	})

	t.Run("EOF in quote", func(t *testing.T) {
		rl, _ := lineFeeder(`echo "a`, "b")
		_, n, err := readCommand(rl, "$ ")
		var ie *incompleteError
		if !errors.As(err, &ie) || n != 2 {
			t.Fatalf("got (%d, %v), want incompleteError after 2 lines", n, err)
		}
		if want := "gish: unexpected EOF while looking for matching `\"'"; err.Error() != want {
			t.Errorf("message = %q, want %q", err.Error(), want)
		}
	})

	t.Run("EOF after backslash", func(t *testing.T) {
		rl, _ := lineFeeder(`echo a \`)
		_, _, err := readCommand(rl, "$ ")
		if err == nil || err.Error() != "gish: syntax error: unexpected end of file" {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("other errors pass through", func(t *testing.T) {
		boom := errors.New("boom")
		calls := 0
		rl := func(string) (string, error) {
			calls++
			if calls == 1 {
				return "ls |", nil
			}
			return "", boom
		}
		if _, _, err := readCommand(rl, "$ "); err != boom {
			t.Fatalf("err = %v, want boom", err)
		}
	})
}

// TestReadCommandTerminal drives readCommand through the real line editor:
// Ctrl+C on a continuation line abandons the whole command, and the next
// command reads normally.
func TestReadCommandTerminal(t *testing.T) {
	r, w := io.Pipe()
	var out strings.Builder
	tm := term.NewTerminal(readWriter{r, &out}, "$ ")
	rl := func(p string) (string, error) {
		tm.SetPrompt(p)
		return tm.ReadLine()
	}
	go io.WriteString(w, "echo 'a\rb\x03echo ok \\\rdone\r\x04") //nolint:errcheck

	if _, n, err := readCommand(rl, "$ "); !errors.Is(err, term.ErrInterrupt) || n != 1 {
		t.Fatalf("got (%d, %v), want ErrInterrupt after 1 line", n, err)
	}
	cmd, n, err := readCommand(rl, "$ ")
	if err != nil || cmd != "echo ok done" || n != 2 {
		t.Fatalf("got (%q, %d, %v), want (%q, 2, nil)", cmd, n, err, "echo ok done")
	}
	if !strings.Contains(out.String(), "> ") {
		t.Errorf("output %q never shows the continuation prompt", out.String())
	}
	if _, _, err := readCommand(rl, "$ "); err != io.EOF {
		t.Fatalf("err = %v, want io.EOF", err)
	}
}

func TestTermHistoryCollapse(t *testing.T) {
	_, cleanup := withTestHistory(t)
	defer cleanup()

	h := newTermHistory()
	h.Add("before")
	h.Add(`echo "a`)
	h.Add(`b"`)
	h.collapse(2, "echo \"a\nb\"")
	if h.Len() != 2 || h.At(0) != "echo \"a\nb\"" || h.At(1) != "before" {
		t.Fatalf("after collapse: len=%d At(0)=%q At(1)=%q", h.Len(), h.At(0), h.At(1))
	}
	h.Add("ls |")
	h.collapse(1, "")
	if h.Len() != 2 || h.At(0) != "echo \"a\nb\"" {
		t.Fatalf("after drop: len=%d At(0)=%q", h.Len(), h.At(0))
	}
	h.collapse(10, "")
	if h.Len() != 0 {
		t.Fatalf("collapse past start: len=%d", h.Len())
	}
}

func TestMultiLineHistoryRoundTrip(t *testing.T) {
	_, cleanup := withTestHistory(t)
	defer cleanup()

	now := time.Now()
	cmd := "echo 'line one\nline two'"
	appendHistory(HistoryEntry{Command: "first", StartTime: now, EndTime: now, SessionID: "1"})
	appendHistory(HistoryEntry{Command: cmd, StartTime: now, EndTime: now, SessionID: "1"})
	appendHistory(HistoryEntry{Command: "last", StartTime: now, EndTime: now, SessionID: "1"})

	entries, err := loadHistory()
	if err != nil || len(entries) != 3 || entries[1].Command != cmd {
		t.Fatalf("loadHistory = %d entries, err %v; want 3 with %q in the middle", len(entries), err, cmd)
	}
	if got, ok := expandHistory("!2"); !ok || got != cmd {
		t.Errorf("!2 = (%q, %v), want %q", got, ok, cmd)
	}
	if got := newTermHistory().At(1); got != cmd {
		t.Errorf("termHistory.At(1) = %q, want %q", got, cmd)
	}
}

// TestScannerREPLMultiLine runs the non-interactive REPL over piped input.
func TestScannerREPLMultiLine(t *testing.T) {
	_, cleanup := withTestHistory(t)
	defer cleanup()
	t.Setenv("GISH_CONFIG_DIR", t.TempDir())
	t.Setenv("GISH_PS2", "")
	os.Unsetenv("GISH_PS2")

	input := strings.Join([]string{
		`echo one \`,
		`  two`,
		`echo "a`,
		`b"`,
		`echo x |`,
		`cat`,
		`echo "unterminated`,
	}, "\n") + "\n"
	var o, e syncBuffer
	RunREPL(&ExecCtx{In: strings.NewReader(input), Out: &o, ErrOut: &e})

	out := o.String()
	for _, want := range []string{"one two\n", "a\nb\n", "x\n", "> "} {
		if !strings.Contains(out, want) {
			t.Errorf("output %q does not contain %q", out, want)
		}
	}
	if want := "gish: unexpected EOF while looking for matching `\"'"; !strings.Contains(e.String(), want) {
		t.Errorf("stderr %q does not contain %q", e.String(), want)
	}

	entries, _ := loadHistory()
	var cmds []string
	for _, en := range entries {
		cmds = append(cmds, en.Command)
	}
	want := []string{"echo one   two", "echo \"a\nb\"", "echo x | cat"}
	if strings.Join(cmds, "\x00") != strings.Join(want, "\x00") {
		t.Errorf("history = %q, want %q", cmds, want)
	}
}
