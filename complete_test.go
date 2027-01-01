package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// withTempDir creates a temp dir populated with the given file/dir names
// (a trailing "/" makes it a directory), chdirs into it for the duration
// of the test, and restores the original working directory on cleanup.
func withTempDir(t *testing.T, names ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range names {
		if name == "" {
			continue
		}
		if name[len(name)-1] == '/' {
			if err := os.MkdirAll(filepath.Join(dir, name), 0o755); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	orig, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chdir(orig) }) //nolint:errcheck

	return dir
}

func TestWordAtCursor(t *testing.T) {
	cases := []struct {
		line      string
		pos       int
		wantStart int
		wantText  string
		wantQuote byte
		wantCmd   bool
	}{
		{"", 0, 0, "", 0, true},
		{"ec", 2, 0, "ec", 0, true},
		{"echo hel", 8, 5, "hel", 0, false},
		{"echo ", 5, 5, "", 0, false},
		{"cat file.out | gr", 17, 15, "gr", 0, true},
		{"cat file.out |& gr", 18, 16, "gr", 0, true},
		{"echo 'hello wor", 15, 5, "hello wor", '\'', false},
		{`echo "hello wor`, 15, 5, "hello wor", '"', false},
		{`echo a\ b`, 9, 5, "a b", 0, false},
		{"echo one two", 8, 5, "one", 0, false},
		// cursor in the middle of a word only sees the prefix before it
		{"echo hello", 7, 5, "he", 0, false},
		// cursor right after a completed pipe, before typing anything
		{"cat file.out |", 14, 14, "", 0, true},
	}

	for _, c := range cases {
		got := wordAtCursor(c.line, c.pos)
		if got.Start != c.wantStart || got.Text != c.wantText || got.Quote != c.wantQuote || got.IsCommand != c.wantCmd {
			t.Errorf("wordAtCursor(%q, %d) = %+v, want {Start:%d Text:%q Quote:%q IsCommand:%v}",
				c.line, c.pos, got, c.wantStart, c.wantText, c.wantQuote, c.wantCmd)
		}
	}
}

func TestFileCandidates(t *testing.T) {
	withTempDir(t, "file.txt", "file.out", "folder/", ".hidden")

	sep := string(filepath.Separator)
	cases := []struct {
		partial string
		want    []string
	}{
		{"fi", []string{"file.out", "file.txt"}},
		{"file.t", []string{"file.txt"}},
		{"fo", []string{"folder" + sep}},
		{"", []string{"file.out", "file.txt", "folder" + sep}}, // .hidden excluded
		{".", []string{".hidden"}},
		{"nope", nil},
	}

	for _, c := range cases {
		got := fileCandidates(c.partial)
		if !equalStrings(got, c.want) {
			t.Errorf("fileCandidates(%q) = %v, want %v", c.partial, got, c.want)
		}
	}
}

func TestFileCandidatesSubdir(t *testing.T) {
	withTempDir(t, "folder/inner.txt", "folder/other.txt", "outside.txt")

	got := fileCandidates("folder/in")
	want := []string{"folder/inner.txt"}
	if !equalStrings(got, want) {
		t.Errorf("fileCandidates(folder/in) = %v, want %v", got, want)
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestCommonPrefix(t *testing.T) {
	cases := []struct {
		in   []string
		want string
	}{
		{nil, ""},
		{[]string{"file.txt"}, "file.txt"},
		{[]string{"file.txt", "file.out"}, "file."},
		{[]string{"foo", "bar"}, ""},
		{[]string{"folder/", "folder/"}, "folder/"},
	}
	for _, c := range cases {
		if got := commonPrefix(c.in); got != c.want {
			t.Errorf("commonPrefix(%v) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestCandidateList(t *testing.T) {
	cases := []struct {
		in   []string
		want string
	}{
		{[]string{"file.out"}, "file.out\n"},
		{[]string{"file.out", "file.txt"}, "file.out\nfile.txt\n"},
	}
	for _, c := range cases {
		if got := candidateList(c.in); got != c.want {
			t.Errorf("candidateList(%v) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestColumnate(t *testing.T) {
	entries := []string{"a", "bb", "ccc", "dddd", "e", "ff"}
	cases := []struct {
		name  string
		width int
		want  string
	}{
		{"unknown width falls back to one per line", 0, "a\nbb\nccc\ndddd\ne\nff\n"},
		{"too narrow for even one column falls back", 1, "a\nbb\nccc\ndddd\ne\nff\n"},
		// down-then-across into 2 rows of 3 cols: {a,dddd} {ccc,e} {... }
		{"fits three columns", 12, "a   ccc   e\nbb  dddd  ff\n"},
		// down-then-across into 4 rows of 2 cols: {a,bb,ccc,dddd} {e,ff}
		{"fits two columns", 8, "a     e\nbb    ff\nccc\ndddd\n"},
		{"fits one column", 4, "a\nbb\nccc\ndddd\ne\nff\n"},
	}
	for _, c := range cases {
		if got := columnate(entries, c.width); got != c.want {
			t.Errorf("%s: columnate(_, %d) = %q, want %q", c.name, c.width, got, c.want)
		}
	}
}

func TestColumnateEmpty(t *testing.T) {
	if got := columnate(nil, 80); got != "" {
		t.Errorf("columnate(nil, 80) = %q, want empty", got)
	}
}

func TestShellEscape(t *testing.T) {
	cases := []struct{ in, want string }{
		{"file.txt", "file.txt"},
		{"a b", `a\ b`},
		{"a|b", `a\|b`},
		{`a"b`, `a\"b`},
	}
	for _, c := range cases {
		if got := shellEscape(c.in); got != c.want {
			t.Errorf("shellEscape(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestCompleteLine(t *testing.T) {
	withTempDir(t, "file.txt", "folder/inner.txt")

	// A directory match's trailing separator is spliced back into the
	// line unquoted, so shellEscape backslash-escapes it just like any
	// other backslash — doubling it on Windows, where
	// filepath.Separator is "\".
	dirSuffix := shellEscape(string(filepath.Separator))

	cases := []struct {
		name     string
		line     string
		pos      int
		wantLine string
		wantPos  int
		wantOK   bool
	}{
		{"unique file completes with trailing space", "cat fi", 6, "cat file.txt ", 13, true},
		{"unique dir completes without trailing space", "cat fo", 6, "cat folder" + dirSuffix, 10 + len(dirSuffix), true},
		{"completing inside a dir keeps going", "cat folder/in", 13, "cat folder/inner.txt ", 21, true},
		{"no matches leaves line untouched", "cat zz", 6, "", 0, false},
		{"non-tab key is ignored", "cat fi", 6, "", 0, false},
	}

	for _, c := range cases {
		key := rune('\t')
		if c.name == "non-tab key is ignored" {
			key = 'a'
		}
		gotLine, gotPos, gotOK := completeLine(c.line, c.pos, key)
		if gotOK != c.wantOK || (c.wantOK && (gotLine != c.wantLine || gotPos != c.wantPos)) {
			t.Errorf("%s: completeLine(%q, %d) = (%q, %d, %v), want (%q, %d, %v)",
				c.name, c.line, c.pos, gotLine, gotPos, gotOK, c.wantLine, c.wantPos, c.wantOK)
		}
	}
}

func TestCompleteLinePartialExtend(t *testing.T) {
	withTempDir(t, "file.txt", "file.out")

	// Ambiguous, but the shared "file." prefix is longer than what was
	// typed, so completion should advance to it and leave the word open
	// for another Tab rather than doing nothing.
	gotLine, gotPos, ok := completeLine("cat fi", 6, '\t')
	wantLine := "cat file."
	if !ok || gotLine != wantLine {
		t.Errorf(`completeLine("cat fi") = (%q, %d, %v), want (%q, _, true)`, gotLine, gotPos, ok, wantLine)
	}
}

func TestEraseLinesBelow(t *testing.T) {
	cases := []struct {
		n    int
		want string
	}{
		{0, ""},
		{1, "\x1b7\x1b[1B\x1b[1M\x1b8"},
		{2, "\x1b7\x1b[1B\x1b[2M\x1b8"},
	}
	for _, c := range cases {
		var b strings.Builder
		eraseLinesBelow(&b, c.n)
		if got := b.String(); got != c.want {
			t.Errorf("eraseLinesBelow(_, %d) = %q, want %q", c.n, got, c.want)
		}
	}
}

// fakeColumner is a completionTerminal stand-in for tests, which have no
// real term.Terminal to query. midLine's zero value (false) means
// CursorOnLastRow reports true — the common case tests care about —
// without every literal needing to set it explicitly.
type fakeColumner struct {
	col     int
	midLine bool
}

func (f fakeColumner) CursorColumn() int     { return f.col }
func (f fakeColumner) CursorOnLastRow() bool { return !f.midLine }

func TestPrintCandidatesBelow(t *testing.T) {
	withTempDir(t, "pfile.txt", "proj/")

	var out strings.Builder
	completionOut = &out
	completionTerm = fakeColumner{col: len("gish> cat p")}
	lastListingLines = 0
	t.Cleanup(func() {
		completionOut = nil
		completionTerm = nil
		lastListingLines = 0
	})

	line := "cat p"
	// "p" is already the shared prefix of both matches, so there's
	// nothing to extend — the candidates should be listed instead, on
	// fresh rows below, with the cursor back at len("gish> ")+len("cat
	// p") = 11 columns in on the (untouched) prompt row.
	gotLine, _, ok := completeLine(line, len(line), '\t')
	if ok {
		t.Errorf(`completeLine(%q) = (%q, _, true), want ok=false (ambiguous)`, line, gotLine)
	}

	want := "\r\npfile.txt\r\nproj" + string(filepath.Separator) + "\r\n\x1b[3A\x1b[11C"
	if out.String() != want {
		t.Errorf("printed = %q, want %q", out.String(), want)
	}
	if lastListingLines != 2 {
		t.Errorf("lastListingLines = %d, want 2", lastListingLines)
	}

	// A second Tab on the same still-ambiguous word should erase the
	// previous listing's 2 lines before printing the new one in its
	// place, rather than stacking a second copy underneath. In the real
	// REPL, PreKeyCallback (which calls clearListing) fires for every
	// key immediately before AutoCompleteCallback runs for that same
	// key; simulate that pairing here since this test calls completeLine
	// directly.
	out.Reset()
	clearListing()
	completeLine(line, len(line), '\t')
	wantSecond := "\x1b7\x1b[1B\x1b[2M\x1b8" + want
	if out.String() != wantSecond {
		t.Errorf("second printed = %q, want %q", out.String(), wantSecond)
	}
}

// TestPrintCandidatesBelowSkipsMidLine guards against a real corruption
// bug: if the cursor isn't on the line's last screen row (e.g. the line
// wraps and the cursor was Left-arrowed back into an earlier row),
// everything below the cursor is actually more of the wrapped line, not
// blank space. Printing a listing there overwrites it — confirmed against
// a real terminal (a pty driven through a VT100 emulator) before this
// guard existed.
func TestPrintCandidatesBelowSkipsMidLine(t *testing.T) {
	withTempDir(t, "pfile.txt", "proj/")

	var out strings.Builder
	completionOut = &out
	completionTerm = fakeColumner{midLine: true}
	lastListingLines = 5 // should be left untouched, not reset to 0
	t.Cleanup(func() {
		completionOut = nil
		completionTerm = nil
		lastListingLines = 0
	})

	printCandidatesBelow(&out, []string{"pfile.txt", "proj/"})

	if out.Len() != 0 {
		t.Errorf("printCandidatesBelow wrote %q while mid-line, want nothing", out.String())
	}
	if lastListingLines != 5 {
		t.Errorf("lastListingLines = %d, want unchanged 5", lastListingLines)
	}
}

func TestClearListing(t *testing.T) {
	var out strings.Builder
	completionOut = &out
	t.Cleanup(func() { completionOut = nil; lastListingLines = 0 })

	// Nothing to clear: a no-op.
	lastListingLines = 0
	clearListing()
	if out.Len() != 0 {
		t.Errorf("clearListing with nothing listed wrote %q, want nothing", out.String())
	}

	lastListingLines = 3
	clearListing()
	want := "\x1b7\x1b[1B\x1b[3M\x1b8"
	if out.String() != want {
		t.Errorf("clearListing erase = %q, want %q", out.String(), want)
	}
	if lastListingLines != 0 {
		t.Errorf("lastListingLines = %d after clearListing, want 0", lastListingLines)
	}
}

// TestCompleteLineClearsStaleListing checks that a listing left on
// screen from a previous Tab gets cleared no matter what the current
// Tab does instead of replacing it with a new one: the word has since
// become a unique match, it's extended to a longer (still ambiguous)
// prefix, or it's still ambiguous with the exact same prefix as before.
func TestCompleteLineClearsStaleListing(t *testing.T) {
	var out strings.Builder
	completionOut = &out
	t.Cleanup(func() {
		completionOut = nil
		lastListingLines = 0
	})

	cases := []struct {
		name  string
		files []string
		line  string
	}{
		{"becomes unique", []string{"pfile.txt", "proj/"}, "cat pf"},
		{"extends to a longer ambiguous prefix", []string{"afile.txt", "afolder/"}, "cat a"},
		{"still ambiguous with the same prefix", []string{"pfile.txt", "proj/"}, "cat p"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			withTempDir(t, c.files...)
			lastListingLines = 2
			out.Reset()

			// PreKeyCallback (clearListing) fires before
			// AutoCompleteCallback (completeLine) for every key in the
			// real REPL; simulate that pairing since this test calls
			// completeLine directly.
			clearListing()
			completeLine(c.line, len(c.line), '\t')

			wantErase := "\x1b7\x1b[1B\x1b[2M\x1b8"
			if got := out.String(); !strings.HasPrefix(got, wantErase) {
				t.Errorf("completeLine(%q) wrote %q, want it to start with the erase sequence %q", c.line, got, wantErase)
			}
		})
	}
}

func TestCompleteLineQuoted(t *testing.T) {
	withTempDir(t, "file with space.txt")

	line := `cat "file`
	gotLine, gotPos, gotOK := completeLine(line, len(line), '\t')
	wantLine := `cat "file with space.txt" `
	if !gotOK || gotLine != wantLine {
		t.Errorf("completeLine(%q) = (%q, %d, %v), want (%q, _, true)", line, gotLine, gotPos, gotOK, wantLine)
	}
}

func TestCompleteLineDirOnlyCommand(t *testing.T) {
	withTempDir(t, "pfile.txt", "proj/")

	// Plain arg completion sees both the file and the directory, so the
	// common prefix is just "p" — nothing new to insert.
	if line, _, ok := completeLine("cat p", 5, '\t'); ok {
		t.Errorf(`completeLine("cat p") = (%q, _, true), want ok=false (ambiguous)`, line)
	}

	// cd is dir-only, so the file is filtered out and "proj/" is unique.
	// Spliced back unquoted, the separator goes through shellEscape like
	// any other backslash, doubling it on Windows.
	gotLine, gotPos, ok := completeLine("cd p", 4, '\t')
	wantLine := "cd proj" + shellEscape(string(filepath.Separator))
	if !ok || gotLine != wantLine {
		t.Errorf(`completeLine("cd p") = (%q, %d, %v), want (%q, _, true)`, gotLine, gotPos, ok, wantLine)
	}
}

func TestCommandForWord(t *testing.T) {
	cases := []struct {
		line string
		pos  int
		want string
	}{
		{"cd p", 4, "cd"},
		{"p", 1, ""},
		{"cat file.out | grep f", 22, "grep"},
		{"cd  ", 4, "cd"},
		{"FOO=1 cd p", 10, "cd"},
		{"FOO=1 BAR=2 cd p", 16, "cd"},
		{"FOO=1 p", 7, ""},
		{"ls | FOO=1 cd p", 15, "cd"},
	}
	for _, c := range cases {
		w := wordAtCursor(c.line, c.pos)
		if got := commandForWord(c.line, w); got != c.want {
			t.Errorf("commandForWord(%q, word at %d) = %q, want %q", c.line, c.pos, got, c.want)
		}
	}
}

func TestCommandCandidates(t *testing.T) {
	bin := t.TempDir()
	for name, mode := range map[string]os.FileMode{
		"gzzexec":  0o755,
		"gzzplain": 0o644,
		"gzzecho":  0o755,
	} {
		if err := os.WriteFile(filepath.Join(bin, name), nil, mode); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(bin, "gzzdir"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)

	RegisterBuiltin("gzzbuiltin", nil)
	t.Cleanup(func() { delete(Builtins, "gzzbuiltin") })
	// Same name as an executable: must be listed once.
	aliases["gzzecho"] = "echo"
	aliases["gzzalias"] = "ls"
	t.Cleanup(func() { delete(aliases, "gzzecho"); delete(aliases, "gzzalias") })

	got := commandCandidates("gzz")
	want := []string{"gzzalias", "gzzbuiltin", "gzzecho", "gzzexec"}
	if runtime.GOOS == "windows" {
		want = append(want, "gzzplain")
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("commandCandidates(gzz) = %v, want %v", got, want)
	}
	if got := commandCandidates(""); got != nil {
		t.Errorf("commandCandidates(\"\") = %v, want nil", got)
	}
}

func TestCompleteLineCommandPosition(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gzzonly"), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	withTempDir(t, "gzzfile")

	cases := []struct{ line, want string }{
		{"gzzo", "gzzonly "},
		{"cat x | gzzo", "cat x | gzzonly "},
		{"cat gzzf", "cat gzzfile "}, // argument position stays a file
	}
	for _, c := range cases {
		got, _, ok := completeLine(c.line, len(c.line), '\t')
		if !ok || got != c.want {
			t.Errorf("completeLine(%q) = (%q, %v), want %q", c.line, got, ok, c.want)
		}
	}
}

func TestFileCandidatesTilde(t *testing.T) {
	home := t.TempDir()
	for _, name := range []string{"Docs/", "Downloads/", "doc.txt"} {
		p := filepath.Join(home, name)
		if strings.HasSuffix(name, "/") {
			os.Mkdir(p, 0o755) //nolint:errcheck
		} else {
			os.WriteFile(p, nil, 0o644) //nolint:errcheck
		}
	}
	t.Setenv("HOME", home)

	sep := string(filepath.Separator)
	got := fileCandidates("~/Do")
	want := []string{"~/Docs" + sep, "~/Downloads" + sep}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("fileCandidates(~/Do) = %v, want %v", got, want)
	}
	if got := fileCandidates("~"); len(got) != 1 || got[0] != "~"+sep {
		t.Errorf("fileCandidates(~) = %v, want [~/]", got)
	}
}

func TestCompleteLineScripted(t *testing.T) {
	withTempDir(t, "gzzfile")
	initTestVM(t)
	if _, err := jsVM.RunString(`
		gish.complete("gzzgit", function (c) {
			if (c.args.length === 0) return ["checkout", "commit", "status", "status"];
			if (c.args[0] === "checkout") return ["main", "dev"];
			if (c.args[0] === "none") return [];
			// anything else: decline
		});
		gish.complete("gzzboom", function () { throw new Error("boom"); });
	`); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		line   string
		want   string
		wantOK bool
	}{
		{"gzzgit sta", "gzzgit status ", true}, // unique, deduped
		{"gzzgit co", "gzzgit commit ", true},
		{"gzzgit c", "gzzgit c", false}, // checkout/commit: common prefix is "c"
		{"gzzgit checkout m", "gzzgit checkout main ", true},
		{"gzzgit none g", "", false},                                       // [] means no candidates, no file fallback
		{"gzzgit other gzzf", "gzzgit other gzzfile ", true},               // declined: file completion
		{"gzzboom gzzf", "gzzboom gzzfile ", true},                         // throwing: file completion
		{"gzzgit status | cat gzzf", "gzzgit status | cat gzzfile ", true}, // own segment only
	}
	for _, c := range cases {
		got, _, ok := completeLine(c.line, len(c.line), '\t')
		if ok != c.wantOK || (ok && got != c.want) {
			t.Errorf("completeLine(%q) = (%q, %v), want (%q, %v)", c.line, got, ok, c.want, c.wantOK)
		}
	}
}

func TestScriptCandidatesContext(t *testing.T) {
	initTestVM(t)
	if _, err := jsVM.RunString(`
		var seen;
		gish.complete("gzzctx", function (c) { seen = JSON.stringify(c); return []; });
	`); err != nil {
		t.Fatal(err)
	}
	line := `echo hi | gzzctx one "two words" th`
	scriptCandidates(line, wordAtCursor(line, len(line)))
	v, err := jsVM.RunString("seen")
	if err != nil {
		t.Fatal(err)
	}
	want := `{"command":"gzzctx","args":["one","two words"],"current":"th","line":"echo hi | gzzctx one \"two words\" th"}`
	if v.String() != want {
		t.Errorf("context = %s, want %s", v.String(), want)
	}
}

func TestScriptedCompletionLeavesWordOpen(t *testing.T) {
	withTempDir(t)
	initTestVM(t)
	if _, err := jsVM.RunString(`
		gish.complete("gzzns", function (c) {
			return ["--format=", "--force", "--fast", "HEAD:", "core.", "dir/", "--no-"];
		});
	`); err != nil {
		t.Fatal(err)
	}
	cases := []struct{ line, want string }{
		{"gzzns --form", "gzzns --format="},
		{"gzzns --forc", "gzzns --force "},
		{"gzzns --fa", "gzzns --fast "},
		{"gzzns HE", "gzzns HEAD:"},
		{"gzzns co", "gzzns core."},
		{"gzzns di", "gzzns dir/"},
		{"gzzns --n", "gzzns --no-"},
	}
	for _, c := range cases {
		got, _, ok := completeLine(c.line, len(c.line), '\t')
		if !ok || got != c.want {
			t.Errorf("completeLine(%q) = (%q, %v), want %q", c.line, got, ok, c.want)
		}
	}
}

func TestScriptedCompletionFollowsAlias(t *testing.T) {
	withTempDir(t)
	initTestVM(t)
	if _, err := jsVM.RunString(`
		var seen;
		gish.complete("gzzreal", function (c) { seen = c.command + ":" + c.args.join(","); return ["status"]; });
		gish.alias("gzzal", "gzzreal -C dir");
		gish.alias("gzzal2", "gzzal --x");
		gish.alias("gzzloop", "gzzloop2");
		gish.alias("gzzloop2", "gzzloop");
		gish.alias("gzzpipe", "gzzreal | cat");
	`); err != nil {
		t.Fatal(err)
	}
	line := "gzzal2 sta"
	got, _, ok := completeLine(line, len(line), '\t')
	if !ok || got != "gzzal2 status " {
		t.Errorf("got (%q, %v)", got, ok)
	}
	if seen := evalString(t, "seen"); seen != "gzzreal:-C,dir,--x" {
		t.Errorf("seen = %q", seen)
	}
	for _, l := range []string{"gzzloop x", "gzzpipe sta"} {
		if _, _, ok := completeLine(l, len(l), '\t'); ok {
			t.Errorf("completeLine(%q) should not complete", l)
		}
	}
}
