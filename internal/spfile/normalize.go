package spfile

import (
	"regexp"
	"strings"
)

// normProcHeader matches the statement keyword that opens a procedure definition,
// once leadingTrivia has stepped past any comments in front of it.
var normProcHeader = regexp.MustCompile(
	`(?i)^(?:CREATE[ \t]+OR[ \t]+ALTER|CREATE|ALTER)[ \t]+(PROC)`)

// Normalize prepares a definition for comparison.
//
// It does exactly four things, and the restraint is the design:
//
//  1. CRLF and lone CR become LF. Files written on Windows versus what the
//     server returns differ here for reasons nobody cares about.
//  2. Trailing whitespace on each line is removed. Editors add it silently.
//  3. Trailing blank lines are removed.
//  4. The opening CREATE, ALTER or CREATE OR ALTER is rewritten to
//     "ALTER PROC…", with a single space before PROC. The header is found
//     after any leading comments and blank lines, because most HRM scripts
//     open with a /* … */ or "-- ====" block. Which keyword the server stores
//     depends on how the procedure was last deployed, not on what it does:
//     SQL Server 2025 keeps "CREATE OR ALTER" as "CREATE   PROCEDURE" and a
//     scripted ALTER as "ALTER   PROCEDURE", padding with spaces where the
//     words it dropped used to be. Treating any of that as a difference would
//     flag every procedure the team writes as CREATE OR ALTER.
//
// Deliberately NOT done: case folding, re-indenting, collapsing runs of
// spaces anywhere else, sorting anything. Those are real differences between
// the file and the server. Smoothing them over would turn this tool into a
// placebo that reports "identical" for procedures that are not.
func Normalize(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")

	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " \t")
	}
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	for len(lines) > 0 && strings.TrimSpace(lines[0]) == "" {
		lines = lines[1:]
	}
	out := strings.Join(lines, "\n")

	at := leadingTrivia(out)
	head := out[at:]
	if m := normProcHeader.FindStringSubmatchIndex(head); m != nil {
		head = "ALTER " + head[m[2]:]
	}
	return out[:at] + head
}

// leadingTrivia returns the length of the whitespace and comments in front of
// the first token. Block comments nest in T-SQL, so depth is tracked; an
// unterminated one swallows the rest, leaving nothing for normProcHeader to match.
func leadingTrivia(s string) int {
	i := 0
	for i < len(s) {
		switch {
		case s[i] == ' ' || s[i] == '\t' || s[i] == '\n':
			i++
		case strings.HasPrefix(s[i:], "--"):
			nl := strings.IndexByte(s[i:], '\n')
			if nl < 0 {
				return len(s)
			}
			i += nl + 1
		case strings.HasPrefix(s[i:], "/*"):
			depth := 0
			for i < len(s) {
				if strings.HasPrefix(s[i:], "/*") {
					depth++
					i += 2
				} else if strings.HasPrefix(s[i:], "*/") {
					depth--
					i += 2
					if depth == 0 {
						break
					}
				} else {
					i++
				}
			}
		default:
			return i
		}
	}
	return i
}

// Equal reports whether a file definition and a server definition match after
// normalisation.
func Equal(fileDef, serverDef string) bool {
	return Normalize(fileDef) == Normalize(serverDef)
}
