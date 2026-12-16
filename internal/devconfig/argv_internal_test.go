package devconfig

import (
	"errors"
	"slices"
	"testing"
)

func TestSplitArgs(t *testing.T) {
	t.Parallel()

	cases := []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"   \t\n", nil},
		{"php artisan serve", []string{"php", "artisan", "serve"}},
		{"  a \t b\nc  ", []string{"a", "b", "c"}},
		{`sh -c 'echo "hi" && ls'`, []string{"sh", "-c", `echo "hi" && ls`}},
		{`echo "a b" 'c d'`, []string{"echo", "a b", "c d"}},
		{`a"b"'c'd`, []string{"abcd"}},
		{`"" x ''`, []string{"", "x", ""}},
		{`a\ b`, []string{"a b"}},
		{`a\"b`, []string{`a"b`}},
		{`'a\b'`, []string{`a\b`}},
		{`"a\"b\\c\$d"`, []string{`a"b\c$d`}},
		{`"a\nb"`, []string{`a\nb`}},
		{"a\\\nb", []string{"ab"}},
		{"\"a\\\nb\"", []string{"ab"}},
		{`$HOME *.php`, []string{"$HOME", "*.php"}},
	}

	for _, c := range cases {
		got, err := splitArgs(c.in)
		if err != nil {
			t.Errorf("splitArgs(%q): %v", c.in, err)

			continue
		}

		if !slices.Equal(got, c.want) {
			t.Errorf("splitArgs(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestSplitArgsErrors(t *testing.T) {
	t.Parallel()

	cases := []struct {
		in   string
		want error
	}{
		{`echo 'a`, errUnterminatedQuote},
		{`echo "a`, errUnterminatedQuote},
		{`echo "a\"`, errUnterminatedQuote},
		{`echo a\`, errTrailingBackslash},
	}

	for _, c := range cases {
		_, err := splitArgs(c.in)
		if !errors.Is(err, c.want) {
			t.Errorf("splitArgs(%q): got %v, want %v", c.in, err, c.want)
		}
	}
}
