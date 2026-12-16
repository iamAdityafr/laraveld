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

	for _, test := range cases {
		got, err := splitArgs(test.in)
		if err != nil {
			t.Errorf("splitArgs(%q): %v", test.in, err)

			continue
		}

		if !slices.Equal(got, test.want) {
			t.Errorf("splitArgs(%q) = %q, want %q", test.in, got, test.want)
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

	for _, test := range cases {
		_, err := splitArgs(test.in)
		if !errors.Is(err, test.want) {
			t.Errorf("splitArgs(%q): got %v, want %v", test.in, err, test.want)
		}
	}
}
