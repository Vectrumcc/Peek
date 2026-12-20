package shellwords

import (
	"reflect"
	"testing"
)

func TestSplit(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"claude mcp add --transport http sentry https://mcp.sentry.dev/mcp", []string{"claude", "mcp", "add", "--transport", "http", "sentry", "https://mcp.sentry.dev/mcp"}},
		{"$ npx skills add 'a b' \"c \\\"d\\\"\" e\\ f", []string{"npx", "skills", "add", "a b", `c "d"`, "e f"}},
		{"claude mcp add x \\\n  --env K=V -- npx -y pkg", []string{"claude", "mcp", "add", "x", "--env", "K=V", "--", "npx", "-y", "pkg"}},
		{"cmd 'it''s' \"\"", []string{"cmd", "its", ""}},
		{"echo a && echo b", []string{"echo", "a"}},
		{"echo a&&echo b", []string{"echo", "a"}},
		{"echo a & echo b", []string{"echo", "a"}},
		{"open https://x/y?a=1&b=2 now", []string{"open", "https://x/y?a=1&b=2", "now"}},
		{"echo a # comment", []string{"echo", "a"}},
		{"echo a#b", []string{"echo", "a#b"}},
		{"echo $HOME \"${X}\"", []string{"echo", "$HOME", "${X}"}},
		{"first\nsecond", []string{"first"}},
		{"  ", nil},
	}
	for _, c := range cases {
		got, err := Split(c.in)
		if err != nil {
			t.Fatalf("%q: %v", c.in, err)
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q:\n got %q\nwant %q", c.in, got, c.want)
		}
	}
}

func TestSplitUnterminated(t *testing.T) {
	for _, in := range []string{"a 'b", `a "b`} {
		if _, err := Split(in); err != ErrUnterminated {
			t.Errorf("%q: err = %v", in, err)
		}
	}
}
