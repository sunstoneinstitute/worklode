package model_test

import (
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

func TestNormalizeEnvironment(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"dev": "dev", "test": "dev", "development": "dev", "staging": "dev",
		"prod": "prod", "production": "prod", "Production": "prod",
		"copilot": "", "github-pages": "", "pypi": "", "dev-apply": "",
	}
	for in, want := range cases {
		if got := model.NormalizeEnvironment(in); got != want {
			t.Errorf("NormalizeEnvironment(%q) = %q, want %q", in, got, want)
		}
	}
}
