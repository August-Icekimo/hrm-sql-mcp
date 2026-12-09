package spfile

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func utf16le(s string) []byte {
	out := []byte{0xFF, 0xFE}
	for _, r := range s {
		out = append(out, byte(r), byte(r>>8))
	}
	return out
}

func TestDecodeReportsEncoding(t *testing.T) {
	cases := []struct {
		name string
		raw  []byte
		want string
		text string
	}{
		{"utf16le bom", utf16le("CREATE PROC 測試"), EncUTF16LE, "CREATE PROC 測試"},
		{"utf8 bom", append([]byte{0xEF, 0xBB, 0xBF}, "SELECT 1"...), EncUTF8BOM, "SELECT 1"},
		{"plain utf8", []byte("SELECT 員工"), EncUTF8, "SELECT 員工"},
		{"ascii", []byte("SELECT 1"), EncUTF8, "SELECT 1"},
		// 0xA4 0x40 is 一 in Big5; it is not valid UTF-8, so it must fall through.
		{"cp950", []byte{'-', '-', ' ', 0xA4, 0x40}, EncCP950, "-- 一"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, enc, err := Decode(c.raw)
			if err != nil {
				t.Fatalf("Decode: %v", err)
			}
			if enc != c.want {
				t.Errorf("encoding = %q, want %q", enc, c.want)
			}
			if got != c.text {
				t.Errorf("text = %q, want %q", got, c.text)
			}
			if !utf8.ValidString(got) {
				t.Errorf("result is not valid UTF-8")
			}
		})
	}
}

// TestStripLiterals pins the cases that make naive scanning wrong. Each of
// these would otherwise cause a false match for a batch separator or a
// procedure header.
func TestStripLiterals(t *testing.T) {
	cases := []struct{ in, keep string }{
		{"SELECT 'GO'", "SELECT"},
		{"SELECT 'it''s GO'", "SELECT"},
		{"-- GO in a comment", ""},
		{"/* GO */ SELECT 1", "SELECT 1"},
		{"/* outer /* inner */ still */ SELECT 2", "SELECT 2"},
		{"SELECT [GO], \"GO\"", "SELECT"},
	}
	for _, c := range cases {
		got := StripLiterals(c.in)
		if len(got) != len(c.in) {
			t.Errorf("StripLiterals(%q) changed length %d -> %d (offsets must stay aligned)",
				c.in, len(c.in), len(got))
		}
		if strings.Contains(got, "GO") {
			t.Errorf("StripLiterals(%q) = %q, still contains GO", c.in, got)
		}
		if c.keep != "" && !strings.Contains(got, c.keep) {
			t.Errorf("StripLiterals(%q) = %q, lost %q", c.in, got, c.keep)
		}
	}
}

func TestSplitBatches(t *testing.T) {
	script := "SELECT 1\nGO\nSELECT 2\ngo 5\nSELECT 3\n"
	b := SplitBatches(script)
	if len(b) != 3 {
		t.Fatalf("got %d batches, want 3: %#v", len(b), b)
	}
	if !strings.Contains(b[1].Text, "SELECT 2") {
		t.Errorf("batch 1 = %q", b[1].Text)
	}

	// A GO that is not alone on its line is not a separator.
	if got := SplitBatches("SELECT 1\nGO SELECT 2\n"); len(got) != 1 {
		t.Errorf("`GO SELECT 2` must not split; got %d batches", len(got))
	}
	// A GO inside a comment is not a separator.
	if got := SplitBatches("SELECT 1\n-- GO\nSELECT 2\n"); len(got) != 1 {
		t.Errorf("commented GO must not split; got %d batches", len(got))
	}
}

func TestParseTextFindsProcs(t *testing.T) {
	script := `
-- this mentions CREATE PROC sp_not_real in a comment
GO
CREATE PROCEDURE [dbo].[sp_Real_One]
AS
BEGIN
    SELECT 1
END
GO
ALTER PROC sp_second AS SELECT 2
`
	s := ParseText(script)
	want := []string{"sp_real_one", "sp_second"}
	if len(s.Procs) != len(want) {
		t.Fatalf("procs = %v, want %v", s.Procs, want)
	}
	for i := range want {
		if s.Procs[i] != want[i] {
			t.Errorf("procs[%d] = %q, want %q", i, s.Procs[i], want[i])
		}
	}
	if !strings.Contains(s.Definition, "sp_Real_One") {
		t.Errorf("definition should be the first proc batch, got %q", s.Definition)
	}

	// Every procedure needs its own batch, not just the first. Keeping only
	// the first would leave sp_second listed in the inventory with nothing to
	// compare against, which reads as "checked" when it was not.
	if len(s.Definitions) != len(want) {
		t.Fatalf("definitions = %d, want %d", len(s.Definitions), len(want))
	}
	second, ok := s.DefinitionOf("sp_second")
	if !ok {
		t.Fatal("no definition captured for sp_second")
	}
	if !strings.Contains(second.Text, "SELECT 2") {
		t.Errorf("sp_second definition = %q, want its own batch", second.Text)
	}
	if strings.Contains(second.Text, "sp_Real_One") {
		t.Error("sp_second picked up the previous procedure's batch")
	}
	if _, ok := s.DefinitionOf("sp_not_here"); ok {
		t.Error("DefinitionOf returned a definition for a procedure this file does not define")
	}
}

// TestParseTextFindsCreateOrAlter pins a regression that reached the shared
// inventory: sp_SRF1000.sql was rescripted as CREATE OR ALTER, the parser
// matched nothing, and the offline audit reported the procedure as
// `missing-script` while its source file sat right there in the repo.
//
// A parse miss here is not a missed row. It inverts the report's meaning for
// the affected procedure, and a gate that cries wolf is one people learn to
// pass with --no-verify.
func TestParseTextFindsCreateOrAlter(t *testing.T) {
	cases := []struct {
		name, script, want string
	}{
		{"create or alter", "CREATE OR ALTER PROCEDURE [dbo].[sp_SRF1000]\nAS\nSELECT 1\n", "sp_srf1000"},
		{"lower case", "create or alter procedure dbo.sp_x\nAS\nSELECT 1\n", "sp_x"},
		{"extra spacing", "CREATE   OR\tALTER  PROC sp_y AS SELECT 1\n", "sp_y"},
		{"plain create still works", "CREATE PROCEDURE sp_z AS SELECT 1\n", "sp_z"},
		{"plain alter still works", "ALTER PROC sp_w AS SELECT 1\n", "sp_w"},
	}
	for _, c := range cases {
		s := ParseText(c.script)
		if len(s.Procs) != 1 || s.Procs[0] != c.want {
			t.Errorf("%s: procs = %v, want [%s]", c.name, s.Procs, c.want)
		}
	}

	// The bare-CREATE alternative must not shadow CREATE OR ALTER. If it did,
	// the match would stop after CREATE and fail on OR, silently dropping the
	// procedure — the exact bug above, reintroduced.
	if s := ParseText("CREATE OR ALTER PROC sp_shadow AS SELECT 1\n"); len(s.Procs) != 1 {
		t.Errorf("alternation order regressed: procs = %v", s.Procs)
	}
}

// TestParseTextFindsDottedNames covers systems that put dots inside a
// bracketed procedure name, as EIP does for every one of its procedures. The
// old pattern allowed only [A-Za-z0-9_] between the brackets, so these files
// parsed as defining nothing and their procedures vanished from the file side
// of the inventory.
func TestParseTextFindsDottedNames(t *testing.T) {
	cases := []struct {
		name, script, want string
	}{
		{"bracketed dotted", "CREATE PROCEDURE [EIP.humanly.BasicSetup.PersonalRestDayBase_1]\nAS\nSELECT 1\n", "eip.humanly.basicsetup.personalrestdaybase_1"},
		{"schema and dotted", "ALTER PROCEDURE [dbo].[EIP.Dashboard_1]\nAS\nSELECT 1\n", "eip.dashboard_1"},
		{"plain schema, dotted name", "CREATE OR ALTER PROC dbo.[EIP.CodeListUpdate_1] AS SELECT 1\n", "eip.codelistupdate_1"},
		{"double quoted", "CREATE PROC \"EIP.x_1\" AS SELECT 1\n", "eip.x_1"},
		{"escaped bracket", "CREATE PROC [a]]b] AS SELECT 1\n", "a]b"},
		{"undelimited dot is schema", "CREATE PROC EIP.Dashboard_1 AS SELECT 1\n", "dashboard_1"},
	}
	for _, c := range cases {
		s := ParseText(c.script)
		if len(s.Procs) != 1 || s.Procs[0] != c.want {
			t.Errorf("%s: procs = %v, want [%s]", c.name, s.Procs, c.want)
		}
	}
}

// TestNormalizeIsRestrained is the important one. A normaliser that is too
// aggressive reports "identical" for procedures that genuinely differ, which
// is worse than having no tool.
func TestNormalizeIsRestrained(t *testing.T) {
	base := "CREATE PROC sp_x\nAS\n    SELECT 1\n"

	shouldMatch := []struct {
		name, other string
	}{
		{"CRLF", "CREATE PROC sp_x\r\nAS\r\n    SELECT 1\r\n"},
		{"trailing spaces", "CREATE PROC sp_x   \nAS\t\n    SELECT 1  \n"},
		{"trailing blank lines", base + "\n\n\n"},
		{"CREATE vs ALTER", "ALTER PROC sp_x\nAS\n    SELECT 1\n"},
		// The server stores CREATE OR ALTER verbatim, so a file deployed that
		// way must still compare equal to one deployed with a plain ALTER.
		{"CREATE OR ALTER vs ALTER", "CREATE OR ALTER PROC sp_x\nAS\n    SELECT 1\n"},
		// What SQL Server 2025 actually stores after CREATE OR ALTER / ALTER.
		{"server pads CREATE", "CREATE   PROC sp_x\nAS\n    SELECT 1\n"},
		{"server pads ALTER", "ALTER   PROC sp_x\nAS\n    SELECT 1\n"},
	}
	for _, c := range shouldMatch {
		if !Equal(base, c.other) {
			t.Errorf("%s: should compare equal\n  a=%q\n  b=%q", c.name, Normalize(base), Normalize(c.other))
		}
	}

	shouldDiffer := []struct {
		name, other string
	}{
		{"different indentation", "CREATE PROC sp_x\nAS\n        SELECT 1\n"},
		{"different case", "CREATE PROC sp_x\nAS\n    select 1\n"},
		{"extra inner spaces", "CREATE PROC sp_x\nAS\n    SELECT  1\n"},
		{"different body", "CREATE PROC sp_x\nAS\n    SELECT 2\n"},
	}
	for _, c := range shouldDiffer {
		if Equal(base, c.other) {
			t.Errorf("%s: must NOT compare equal — smoothing this over makes the tool a placebo", c.name)
		}
	}
}

// TestNormalizeFindsHeaderAfterComments covers the HRM layout: a comment block
// first, then the header. Before this, the anchor at the start of the whole
// text never reached the header, so every CREATE OR ALTER file read as
// "differs" against the server (2026-12-09, sp_SRC0500/0600).
func TestNormalizeFindsHeaderAfterComments(t *testing.T) {
	file := "/*\n@ccc: year /* nested */ note\n*/\n-- ====\n\nCREATE OR ALTER procedure [dbo].[sp_x](@a int)\nas\nselect 1\n"
	server := "/*\n@ccc: year /* nested */ note\n*/\n-- ====\n\nCREATE   procedure [dbo].[sp_x](@a int)\nas\nselect 1\n"
	if !Equal(file, server) {
		t.Fatalf("header after comments should fold:\n  a=%q\n  b=%q", Normalize(file), Normalize(server))
	}
	if Equal(file, strings.Replace(server, "-- ====", "-- ====!", 1)) {
		t.Error("the comment block itself must still be compared")
	}
	// Only the opening header folds; a CREATE inside the body is real text.
	body := "ALTER PROC sp_x\nAS\nEXEC('CREATE   PROC sp_y AS SELECT 1')\n"
	if Equal(body, strings.Replace(body, "CREATE   PROC sp_y", "ALTER PROC sp_y", 1)) {
		t.Error("a CREATE inside the body must not be normalised")
	}
	// Spacing elsewhere on the header line is still a real difference.
	if Equal("CREATE PROC sp_x (@a int)\nAS\nSELECT 1\n", "CREATE PROC sp_x  (@a int)\nAS\nSELECT 1\n") {
		t.Error("only the gap before PROC is folded")
	}
}

func TestDiff(t *testing.T) {
	a := "CREATE PROC sp_x\nAS\nSELECT 1\nSELECT 2\n"
	b := "ALTER PROC sp_x\nAS\nSELECT 1\n-- added\nSELECT 2\n"

	if d := Diff("file", a, "server", a, 3); d != "" {
		t.Errorf("identical input must produce empty diff, got:\n%s", d)
	}
	d := Diff("file", a, "server", b, 3)
	if d == "" {
		t.Fatal("expected a diff")
	}
	if !strings.Contains(d, "+-- added") {
		t.Errorf("diff should show the added line:\n%s", d)
	}
	// CREATE vs ALTER is normalised away, so it must not appear as a change.
	if strings.Contains(d, "-CREATE") || strings.Contains(d, "+ALTER") {
		t.Errorf("CREATE/ALTER must be normalised, not reported:\n%s", d)
	}
	// Count body lines only; the "+++ server" / "--- file" headers also begin
	// with + and -, and counting those was this test's own first bug.
	var adds, dels int
	for _, ln := range strings.Split(d, "\n") {
		switch {
		case strings.HasPrefix(ln, "+++"), strings.HasPrefix(ln, "---"):
		case strings.HasPrefix(ln, "+"):
			adds++
		case strings.HasPrefix(ln, "-"):
			dels++
		}
	}
	if adds != 1 || dels != 0 {
		t.Errorf("expected exactly 1 addition and 0 deletions, got +%d -%d:\n%s", adds, dels, d)
	}
}
