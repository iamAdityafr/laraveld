package watch

import (
	"testing"

	"github.com/stubbedev/laraveld/internal/laravel"
)

func TestClassify(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		paths []string
		want  Kind
	}{
		{name: "empty", paths: nil, want: Code},
		{name: "code", paths: []string{"app/Models/User.php", "routes/web.php"}, want: Code},
		{name: "env", paths: []string{laravel.DotEnv}, want: Env},
		{name: "env variant", paths: []string{".env.testing"}, want: Env},
		{name: "env-like name", paths: []string{".envrc"}, want: Code},
		{name: "nested env", paths: []string{"app/.env"}, want: Code},
		{name: "lock", paths: []string{laravel.ComposerLockFile}, want: Dependencies},
		{name: "nested lock", paths: []string{"packages/x/composer.lock"}, want: Code},
		{name: "code and env", paths: []string{"app/x.php", laravel.DotEnv}, want: Env},
		{name: "all", paths: []string{laravel.DotEnv, laravel.ComposerLockFile, "app/x.php"}, want: Dependencies},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got := Classify(test.paths)
			if got != test.want {
				t.Errorf("Classify(%q) = %d, want %d", test.paths, got, test.want)
			}
		})
	}
}
