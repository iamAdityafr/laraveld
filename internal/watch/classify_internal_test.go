package watch

import "testing"

func TestClassify(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		paths []string
		want  Kind
	}{
		{name: "empty", paths: nil, want: Code},
		{name: "code", paths: []string{"app/Models/User.php", "routes/web.php"}, want: Code},
		{name: "env", paths: []string{".env"}, want: Env},
		{name: "env variant", paths: []string{".env.testing"}, want: Env},
		{name: "env-like name", paths: []string{".envrc"}, want: Code},
		{name: "nested env", paths: []string{"app/.env"}, want: Code},
		{name: "lock", paths: []string{"composer.lock"}, want: Dependencies},
		{name: "nested lock", paths: []string{"packages/x/composer.lock"}, want: Code},
		{name: "code and env", paths: []string{"app/x.php", ".env"}, want: Env},
		{name: "all", paths: []string{".env", "composer.lock", "app/x.php"}, want: Dependencies},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := Classify(tc.paths); got != tc.want {
				t.Errorf("Classify(%q) = %d, want %d", tc.paths, got, tc.want)
			}
		})
	}
}
