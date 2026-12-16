package truncate_test

import (
	"testing"

	"github.com/stubbedev/laraveld/internal/truncate"
)

const ascii = "abc"

func TestUTF8NeverSplitsASequence(t *testing.T) {
	t.Parallel()

	cases := []struct {
		text string
		max  int
		want string
	}{
		{text: ascii, max: 5, want: ascii},
		{text: ascii, max: 2, want: "ab"},
		{text: "aé", max: 2, want: "a"},
		{text: "aé", max: 3, want: "aé"},
		{text: "é", max: 0, want: ""},
	}

	for _, tc := range cases {
		if got := truncate.UTF8(tc.text, tc.max); got != tc.want {
			t.Errorf("UTF8(%q, %d) = %q, want %q", tc.text, tc.max, got, tc.want)
		}
	}
}
