package test

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// decidedByFiles is a Compose file that leaves Nori nothing to choose about two folders and
// three secrets. API_KEY is a file and a variable, and COPY has the password as text.
const decidedByFiles = `
services:
  web:
    image: nginx
    environment: {DB_PASSWORD: "${DB_PASSWORD}", GREETING: "$$${DB_PASSWORD}", COPY: "$$correct-horse", API_KEY: "${API_KEY}"}
    volumes: ["./none:/none", "./empty:/empty"]
    secrets: [API_KEY]
secrets: {API_KEY: {environment: API_KEY}}
`

// valuesOfFiles are the values of decidedByFiles that nothing shows.
var valuesOfFiles = []string{"correct-horse", "quiet-otter"}

// writeDecidedByFiles writes decidedByFiles with what is beside it, and returns its path.
func (c *computer) writeDecidedByFiles() string {
	c.t.Helper()
	path := c.writeCompose(decidedByFiles, map[string]string{".env": "DB_PASSWORD=correct-horse\nAPI_KEY=quiet-otter\n"})
	if err := os.Mkdir(filepath.Join(filepath.Dir(path), "empty"), 0o700); err != nil {
		c.t.Fatal(err)
	}
	return path
}

func TestPlanWarnsOfWhatTheFilesDecide(t *testing.T) {
	t.Parallel()
	const ofDollar = " is a secret, because it has a $ right before another one, and an app of Nori can have that only in a secret. To have it as text, change it in the Compose file"
	want := []string{
		"secrets: API_KEY is a secret, because the Compose file has it as one. If it is not, put it in configs of the Compose file",
		"secrets: COPY" + ofDollar,
		"secrets: GREETING" + ofDollar,
		"web volumes: ./none does not exist, so it becomes a volume, as a folder. If the app needs a file or a folder of yours there, put it at that path, or correct the path in volumes of the Compose file",
		"web volumes: ./empty is an empty folder, so it becomes a volume. If the app needs files from it, put them there, or correct the path in volumes of the Compose file",
	}
	_, admin, _ := startServerWithMachine(t)
	path := admin.writeDecidedByFiles()

	t.Run("to a tool", func(t *testing.T) {
		t.Parallel()
		plan := admin.in(t).planOf(path)
		if !plan.Importable {
			t.Errorf("the stops are %+v, want none", plan.Stops)
		}
		var got []string
		for _, warning := range plan.Warnings {
			if warning.Service == "" && warning.Option == "volumes" {
				continue // about every volume
			}
			got = append(got, strings.TrimSpace(warning.Service+" "+warning.Option)+": "+warning.Text)
			if len(warning.Fixes) != 0 {
				t.Errorf("the warning %q names the options %q, want none", warning.Text, warning.Fixes)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("the warnings are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		for _, choice := range plan.Choices {
			if len(choice.Fixes) == 0 {
				t.Errorf("the choice %+v names no option", choice)
			}
		}
		if got, want := plan.secretNames(), []string{"API_KEY", "COPY", "DB_PASSWORD", "GREETING"}; !slices.Equal(got, want) {
			t.Errorf("the secrets are %q, want %q", got, want)
		}
		if len(plan.Volumes) != 2 {
			t.Errorf("the volumes are %+v, want one for each folder", plan.Volumes)
		}
	})
	t.Run("to a person", func(t *testing.T) {
		t.Parallel()
		shown := admin.in(t).nori("", "import", path).stdout
		_, warnings, _ := strings.Cut(shown, "\nBefore you import\n")
		for _, line := range want {
			if !strings.Contains(warnings, "  "+line+"\n") {
				t.Errorf("import printed:\n%s\nwant it to say before the import: %s", shown, line)
			}
			if times := strings.Count(shown, line); times != 1 {
				t.Errorf("import printed %d times, want once: %s", times, line)
			}
		}
	})
	t.Run("without the values", func(t *testing.T) {
		t.Parallel()
		admin := admin.in(t)
		text, tool := admin.nori("", "import", path), admin.nori("", "import", path, "--json")
		for _, value := range valuesOfFiles {
			if strings.Contains(text.stdout+text.stderr+tool.stdout+tool.stderr, value) {
				t.Errorf("the plan shows %q", value)
			}
		}
	})
}

func TestAppReceivesExactlyTheSecretsThatTheFilesDecide(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	r := admin.operate("import", admin.writeDecidedByFiles(), "--yes")
	if r.exitCode != 0 {
		t.Fatalf("import exited with %d: %s", r.exitCode, r.stderr)
	}
	for _, value := range valuesOfFiles {
		if strings.Contains(r.stdout+r.stderr, value) {
			t.Errorf("import shows %q", value)
		}
	}

	id := readJSON[app](admin, "app", "show", "umami/web").ID
	variables := map[string]string{"DB_PASSWORD": "correct-horse", "GREETING": "$correct-horse", "COPY": "$correct-horse", "API_KEY": "quiet-otter"}
	if got := web.variablesInSecrets(id); !maps.Equal(got, variables) {
		t.Errorf("the app receives the variables %q, want %q", got, variables)
	}
	files := map[string]string{"/run/secrets/API_KEY uid=0,gid=0,mode=0444": "quiet-otter"}
	if got := web.filesInSecrets(id); !maps.Equal(got, files) {
		t.Errorf("the app receives the files %q, want %q", got, files)
	}
}
