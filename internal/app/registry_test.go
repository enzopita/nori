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
		t.Run(image, func(t *testing.T) {
			t.Parallel()
			got, err := app.RegistryOf(image)
			if err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Errorf("it is in %s, want %s", got, want)
			}
			if err := app.CheckRegistry(want); err != nil {
				t.Errorf("%s is refused: %v", want, err)
			}
		})
	}
}

func TestRegistryThatNoImageCanHaveIsRefused(t *testing.T) {
	t.Parallel()
	for _, name := range []string{
		"", "ghcr", "GHCR.io", "index.docker.io", "https://ghcr.io", "ghcr.io/", "ghcr.io/owner", "ghcr.io:", "ghcr.io:http", "gh cr.io", "octocat@ghcr.io", "ghcr.io\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := app.CheckRegistry(name); err == nil {
				t.Error("it is accepted")
			}
		})
	}
}
