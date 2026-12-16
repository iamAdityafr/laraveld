package app

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/stubbedev/laraveld/internal/devconfig"
	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/testfs"
)

func TestConfigFileCheck(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		content string
		status  string
		detail  string
	}{
		{name: "no file", content: "", status: statusOK, detail: "no " + devconfig.FileName},
		{name: "valid", content: `{"serve": {"workers": 3}}`, status: statusOK, detail: devconfig.FileName},
		{name: "invalid", content: `{"serve": {"wrokers": 3}}`, status: statusError, detail: "/serve/wrokers"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			if c.content != "" {
				testfs.Write(t, filepath.Join(dir, devconfig.FileName), c.content)
			}

			got := configFileCheck(laravel.New(dir, laravel.Options{EnvName: "", PHPBin: "", Cache: nil}))
			if got.Name != doctorCheckConfigFile || got.Status != c.status || !strings.Contains(got.Detail, c.detail) {
				t.Errorf("got %+v, want status %s with %q in the detail", got, c.status, c.detail)
			}
		})
	}
}
