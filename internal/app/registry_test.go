package app_test

import (
	"testing"

	"github.com/enzopita/nori/internal/app"
)

func TestRegistryIsTheOneThatTheNameOfAnImageSays(t *testing.T) {
	t.Parallel()
	for image, want := range map[string]string{
		"nginx":                          "docker.io",
		"owner/site":                     "docker.io",
		"index.docker.io/owner/site":     "docker.io",
		"ghcr.io/owner/site:2":           "ghcr.io",
		"GHCR.io/owner/site:2":           "ghcr.io",
		"Index.Docker.io/owner/site":     "docker.io",
		"registry.example.com:5000/a:b":  "registry.example.com:5000",
		"localhost/site":                 "localhost",
		"registry:5000/site":             "registry:5000",
		"[2001:db8::1]:5000/site":        "[2001:db8::1]:5000",
		"127.0.0.1:5000/a/b/c@" + digest: "127.0.0.1:5000",
	} {
		got, err := app.RegistryOf(image)
		if err != nil {
			t.Errorf("%s: %v", image, err)
			continue
		}
		if got != want {
			t.Errorf("%s is in %s, want %s", image, got, want)
		}
		if err := app.CheckRegistry(want); err != nil {
			t.Errorf("%s is refused: %v", want, err)
		}
	}
}

func TestRegistryThatNoImageCanHaveIsRefused(t *testing.T) {
	t.Parallel()
	for _, name := range []string{
		"", "ghcr", "GHCR.io", "index.docker.io", "https://ghcr.io", "ghcr.io/", "ghcr.io/owner", "ghcr.io:", "ghcr.io:http", "gh cr.io", "octocat@ghcr.io", "ghcr.io\n",
	} {
		if err := app.CheckRegistry(name); err == nil {
			t.Errorf("%q is accepted", name)
		}
	}
}
