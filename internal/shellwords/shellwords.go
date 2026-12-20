// Package shellwords splits a pasted POSIX shell command line into words.
// It understands the quoting people paste from READMEs (single and double
// quotes, backslash escapes, line continuations) but expands nothing: $VARS
// stay literal and operators like | or && end the command.
package shellwords

import (
	"errors"
	"strings"
)

// ErrUnterminated is returned for an unclosed quote.
var ErrUnterminated = errors.New("unterminated quote")

// Split returns the words of the first command in s. A leading "$ " prompt
// is dropped, and parsing stops at an unquoted |, ;, &, # (comment) or a
// newline that isn't escaped. An & between two characters of a word is kept,
// since that is an unquoted URL query far more often than a background job.
func Split(s string) ([]string, error) {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "$ ")
	var (
		words []string
		cur   strings.Builder
		have  bool // cur holds a word, even an empty quoted one
	)
	flush := func() {
		if have {
			words = append(words, cur.String())
			cur.Reset()
			have = false
		}
	}
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		switch {
		case c == '\\':
			if i+1 < len(rs) {
				i++
				if rs[i] == '\r' && i+1 < len(rs) && rs[i+1] == '\n' {
					i++
				}
				if rs[i] != '\n' { // backslash-newline joins lines
					cur.WriteRune(rs[i])
					have = true
				}
			}
		case c == '\'':
			j := i + 1
			for j < len(rs) && rs[j] != '\'' {
				j++
			}
			if j >= len(rs) {
				return nil, ErrUnterminated
			}
			cur.WriteString(string(rs[i+1 : j]))
			have = true
			i = j
		case c == '"':
			j := i + 1
			for ; j < len(rs) && rs[j] != '"'; j++ {
				if rs[j] == '\\' && j+1 < len(rs) && strings.ContainsRune("\"\\$`\n", rs[j+1]) {
					j++
					if rs[j] != '\n' {
						cur.WriteRune(rs[j])
					}
					continue
				}
				cur.WriteRune(rs[j])
			}
			if j >= len(rs) {
				return nil, ErrUnterminated
			}
			have = true
			i = j
		case c == ' ' || c == '\t' || c == '\r':
			flush()
		case c == '&' && have && i+1 < len(rs) && !strings.ContainsRune(" \t\r\n&", rs[i+1]):
			// A lone & inside a word is almost always an unquoted URL query
			// (?a=1&b=2) pasted from docs, not a background operator.
			cur.WriteRune(c)
		case c == '\n' || c == '|' || c == ';' || c == '&':
			flush()
			return words, nil
		case c == '#' && !have:
			return words, nil
		default:
			cur.WriteRune(c)
			have = true
		}
	}
	flush()
	return words, nil
}
