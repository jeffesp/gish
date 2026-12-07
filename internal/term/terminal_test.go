package term

import (
	"io"
	"slices"
	"strings"
	"testing"
)

// newTestTerminal returns a Terminal wired to an in-memory pipe: writes to
// the returned io.Writer become ReadLine's input, and out captures
// everything the Terminal echoes back.
func newTestTerminal(prompt string) (tm *Terminal, in io.Writer, out *strings.Builder) {
	r, w := io.Pipe()
	out = &strings.Builder{}
	tm = NewTerminal(struct {
		io.Reader
		io.Writer
	}{r, out}, prompt)
	return tm, w, out
}

// sendAsync writes s to in on its own goroutine, since io.Pipe's Write
// blocks until ReadLine (running on the test's goroutine) reads it.
func sendAsync(in io.Writer, s string) {
	go io.WriteString(in, s) //nolint:errcheck
}

func TestReadLineBasic(t *testing.T) {
	tm, in, _ := newTestTerminal("p> ")

	sendAsync(in, "hello\r")
	line, err := tm.ReadLine()
	if err != nil || line != "hello" {
		t.Fatalf("ReadLine = (%q, %v), want (%q, nil)", line, err, "hello")
	}
}

func TestCtrlCAbortsLineWithoutEOF(t *testing.T) {
	tm, in, out := newTestTerminal("p> ")

	sendAsync(in, "echo hi\x03echo bye\r")
	line, err := tm.ReadLine()
	if err != ErrInterrupt {
		t.Fatalf("ReadLine = (%q, %v), want ErrInterrupt (Ctrl+C must not EOF)", line, err)
	}
	if line != "" {
		t.Fatalf("line = %q, want empty (the partial line is discarded)", line)
	}
	if !strings.Contains(out.String(), "^C") {
		t.Errorf("output %q does not contain the ^C echo", out.String())
	}

	// The bytes after the ^C stay buffered for the next ReadLine.
	//
	// Regression: Ctrl+C used to return "", io.EOF directly from
	// readLine's decode loop, skipping the bookkeeping that advances
	// t.remainder past the consumed byte. That left the stale byte in
	// the buffer, so the very next ReadLine replayed it and returned
	// io.EOF again, forever. Confirm the following calls work normally.
	line, err = tm.ReadLine()
	if err != nil || line != "echo bye" {
		t.Fatalf("second ReadLine = (%q, %v), want (%q, nil)", line, err, "echo bye")
	}
	sendAsync(in, "ok\r")
	line, err = tm.ReadLine()
	if err != nil || line != "ok" {
		t.Fatalf("third ReadLine = (%q, %v), want (%q, nil)", line, err, "ok")
	}
}

func TestCtrlCIsNotAddedToHistory(t *testing.T) {
	tm, in, _ := newTestTerminal("p> ")

	sendAsync(in, "first\rabandoned\x03")
	if line, err := tm.ReadLine(); err != nil || line != "first" {
		t.Fatalf("ReadLine = (%q, %v), want (%q, nil)", line, err, "first")
	}
	if _, err := tm.ReadLine(); err != ErrInterrupt {
		t.Fatalf("err = %v, want ErrInterrupt", err)
	}
	if n := tm.History.Len(); n != 1 || tm.History.At(0) != "first" {
		t.Fatalf("history has %d entries (latest %q), want just %q", n, tm.History.At(0), "first")
	}
}

func TestEmbeddedNewlineIsDrawnAsGlyph(t *testing.T) {
	tm, in, out := newTestTerminal("p> ")
	tm.History.Add("echo 'a\nb'")

	// Up recalls the multi-line entry; Enter submits it unchanged.
	sendAsync(in, "\x1b[A\r")
	line, err := tm.ReadLine()
	if err != nil || line != "echo 'a\nb'" {
		t.Fatalf("ReadLine = (%q, %v), want (%q, nil)", line, err, "echo 'a\nb'")
	}
	if !strings.Contains(out.String(), "echo 'a↵b'") {
		t.Errorf("output %q does not draw the newline as ↵", out.String())
	}
	if strings.Contains(out.String(), "a\nb") {
		t.Errorf("output %q writes a raw newline inside the line", out.String())
	}
}

func TestCtrlDOnEmptyLineIsEOF(t *testing.T) {
	tm, in, _ := newTestTerminal("p> ")

	sendAsync(in, "\x04")
	line, err := tm.ReadLine()
	if err != io.EOF {
		t.Fatalf("err = %v, want io.EOF", err)
	}
	if line != "" {
		t.Fatalf("line = %q, want empty", line)
	}
}

func TestCtrlDMidLineDeletesForward(t *testing.T) {
	tm, in, _ := newTestTerminal("p> ")

	// "ab", Left (Ctrl+B), Ctrl+D (forward-deletes 'b'), Enter.
	sendAsync(in, "ab\x02\x04\r")
	line, err := tm.ReadLine()
	if err != nil {
		t.Fatalf("ReadLine: %v", err)
	}
	if line != "a" {
		t.Fatalf("line = %q, want %q (Ctrl+D with text left should forward-delete, not EOF)", line, "a")
	}
}

func TestPreKeyCallbackFiresForBoundAndUnboundKeys(t *testing.T) {
	tm, in, _ := newTestTerminal("p> ")

	var seen []rune
	tm.PreKeyCallback = func(_ string, _ int, key rune) {
		seen = append(seen, key)
	}

	// 'x' is unbound (falls through to the default case); Ctrl+A (Home)
	// is a built-in binding that AutoCompleteCallback would never see.
	sendAsync(in, "x\x01\r")
	line, err := tm.ReadLine()
	if err != nil {
		t.Fatalf("ReadLine: %v", err)
	}
	if line != "x" {
		t.Fatalf("line = %q, want %q", line, "x")
	}

	want := []rune{'x', keyHome, keyEnter}
	if !slices.Equal(seen, want) {
		t.Fatalf("PreKeyCallback saw keys %v, want %v", seen, want)
	}
}

func TestPreKeyCallbackSkipsPaste(t *testing.T) {
	tm, in, _ := newTestTerminal("p> ")

	calls := 0
	tm.PreKeyCallback = func(string, int, rune) { calls++ }

	// Bracketed paste of "ab", then a real typed 'c', then Enter.
	sendAsync(in, "\x1b[200~ab\x1b[201~c\r")
	line, err := tm.ReadLine()
	if err != nil {
		t.Fatalf("ReadLine: %v", err)
	}
	if line != "abc" {
		t.Fatalf("line = %q, want %q", line, "abc")
	}
	// Only 'c' and Enter should reach PreKeyCallback; the pasted 'a'/'b'
	// (and the paste markers themselves) are not real keys.
	if calls != 2 {
		t.Fatalf("PreKeyCallback called %d times, want 2 (c, Enter)", calls)
	}
}

func TestReadPasswordDisablesCallbacks(t *testing.T) {
	tm, in, _ := newTestTerminal("p> ")

	var autoCalls, preCalls int
	tm.AutoCompleteCallback = func(string, int, rune) (string, int, bool) {
		autoCalls++
		return "", 0, false
	}
	tm.PreKeyCallback = func(string, int, rune) { preCalls++ }

	sendAsync(in, "sekrit\r")
	pw, err := tm.ReadPassword("pw> ")
	if err != nil {
		t.Fatalf("ReadPassword: %v", err)
	}
	if pw != "sekrit" {
		t.Fatalf("password = %q, want %q", pw, "sekrit")
	}
	if autoCalls != 0 || preCalls != 0 {
		t.Fatalf("callbacks fired during ReadPassword: autoCalls=%d preCalls=%d, want 0, 0", autoCalls, preCalls)
	}

	// Both should be back in effect for a normal ReadLine afterward.
	sendAsync(in, "y\r")
	line, err := tm.ReadLine()
	if err != nil || line != "y" {
		t.Fatalf("ReadLine after ReadPassword = (%q, %v), want (%q, nil)", line, err, "y")
	}
	if autoCalls == 0 || preCalls == 0 {
		t.Fatalf("callbacks not restored after ReadPassword: autoCalls=%d preCalls=%d, want >0, >0", autoCalls, preCalls)
	}
}

func TestCursorColumn(t *testing.T) {
	tm, in, _ := newTestTerminal("gish> ") // 6 columns

	type observation struct {
		key rune
		col int
	}
	var got []observation
	tm.PreKeyCallback = func(_ string, _ int, key rune) {
		got = append(got, observation{key, tm.CursorColumn()})
	}

	// Tab has no AutoCompleteCallback registered here, so it's a no-op
	// (not printable, nothing to insert) — included to confirm the
	// column doesn't drift when a key does nothing.
	sendAsync(in, "ab\tcd\r")
	line, err := tm.ReadLine()
	if err != nil {
		t.Fatalf("ReadLine: %v", err)
	}
	if line != "abcd" {
		t.Fatalf("line = %q, want %q", line, "abcd")
	}

	want := []observation{
		{'a', 6},       // "gish> "
		{'b', 7},       // "gish> a"
		{'\t', 8},      // "gish> ab"
		{'c', 8},       // "gish> ab" (Tab was a no-op)
		{'d', 9},       // "gish> abc"
		{keyEnter, 10}, // "gish> abcd"
	}
	if len(got) != len(want) {
		t.Fatalf("got %d observations %+v, want %d %+v", len(got), got, len(want), want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("observation %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestCursorOnLastRow(t *testing.T) {
	tm, in, _ := newTestTerminal("p> ") // 3-column prompt
	tm.SetSize(10, 24)                  // narrow enough to force a wrap

	type observation struct {
		key    rune
		onLast bool
	}
	var got []observation
	tm.PreKeyCallback = func(_ string, _ int, key rune) {
		got = append(got, observation{key, tm.CursorOnLastRow()})
	}

	// "p> " (3) + "abcdefghij" (10) = 13 columns, wrapping across two
	// 10-column rows. Ctrl+A (Home) jumps to the start — row 0, not the
	// last row — and Ctrl+E (End) jumps back to the end.
	sendAsync(in, "abcdefghij\x01\x05\r")
	line, err := tm.ReadLine()
	if err != nil {
		t.Fatalf("ReadLine: %v", err)
	}
	if line != "abcdefghij" {
		t.Fatalf("line = %q, want %q", line, "abcdefghij")
	}

	want := []observation{
		{'a', true}, {'b', true}, {'c', true}, {'d', true}, {'e', true},
		{'f', true}, {'g', true}, {'h', true}, {'i', true}, {'j', true},
		{keyHome, true},  // observed before Home moves the cursor: still at the end
		{keyEnd, false},  // observed before End moves the cursor: now at the start (row 0)
		{keyEnter, true}, // observed before Enter: back at the end
	}
	if len(got) != len(want) {
		t.Fatalf("got %d observations %+v, want %d %+v", len(got), got, len(want), want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("observation %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// wordMoveLine types text, sends keys, inserts "|" at the resulting
// cursor position, and returns the submitted line.
func wordMoveLine(t *testing.T, text, keys string) string {
	t.Helper()
	tm, in, _ := newTestTerminal("p> ")
	sendAsync(in, text+keys+"|\r")
	line, err := tm.ReadLine()
	if err != nil {
		t.Fatalf("ReadLine: %v", err)
	}
	return line
}

func TestAlnumWordMovement(t *testing.T) {
	const altB, altF = "\x1bb", "\x1bf"
	tests := []struct {
		name, text, keys, want string
	}{
		{"alt-b stops after slash", "cd a/b", altB, "cd a/|b"},
		{"alt-b twice", "cd a/b", altB + altB, "cd |a/b"},
		{"alt-b skips punctuation run", "foo --bar", altB, "foo --|bar"},
		{"alt-b at start is a no-op", "ab", altB + altB, "|ab"},
		{"alt-f stops at slash", "a/b c", "\x01" + altF, "a|/b c"},
		{"alt-f twice", "a/b c", "\x01" + altF + altF, "a/b| c"},
		{"alt-f at end is a no-op", "ab", altF, "ab|"},
		{"digits count as word chars", "x a1_b2", altB, "x a1_|b2"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := wordMoveLine(t, tc.text, tc.keys); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestWhitespaceWordMovement(t *testing.T) {
	const ctrlLeft, ctrlRight = "\x1b[1;5D", "\x1b[1;5C"
	tests := []struct {
		name, text, keys, want string
	}{
		{"ctrl-left skips all of a/b", "cd a/b", ctrlLeft, "cd |a/b"},
		{"ctrl-left twice", "cd a/b", ctrlLeft + ctrlLeft, "|cd a/b"},
		{"ctrl-right skips all of a/b", "a/b c", "\x01" + ctrlRight, "a/b |c"},
		{"alt-left still works", "cd a/b", "\x1b[1;3D", "cd |a/b"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := wordMoveLine(t, tc.text, tc.keys); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
