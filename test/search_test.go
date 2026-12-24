package test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// Every secret of a test is looked for in everything that Nori writes in that test
// and in its subtests: what each command prints, what the server and the agents
// print, their data, and the homes of the computers, which have the unit files. No
// test has to ask for it. The only places where one can be are the answer of a command
// that shows a new secret on request, and the unit of an app that exposesSecrets names.

var (
	searchedMutex sync.Mutex
	// searched are the secrets that nobody may find, in each way in which a program
	// could write one, by the name of the test.
	searched = map[string][][]byte{}
	// exposing are the files that can have a secret of a test, by the name of the test.
	exposing = map[string][]string{}
)

// shortestSearched is how many bytes a secret needs for the tests to look for it.
// Shorter texts are there by chance.
const shortestSearched = 8

// testAround returns the name of the test that has a subtest.
func testAround(t *testing.T) string {
	t.Helper()
	name, _, _ := strings.Cut(t.Name(), "/")
	return name
}

// markPattern finds the part of most secrets of the tests that nothing else has.
var markPattern = regexp.MustCompile(`walrus-[0-9]`)

// searchFor makes the test fail if Nori writes a secret from now on.
func searchFor(t *testing.T, value string) {
	t.Helper()
	if len(value) < shortestSearched {
		return
	}
	inJSON := func(escapeHTML bool) string {
		var text bytes.Buffer
		encoder := json.NewEncoder(&text)
		encoder.SetEscapeHTML(escapeHTML)
		if err := encoder.Encode(value); err != nil {
			t.Fatal(err)
		}
		return strings.TrimSuffix(strings.TrimPrefix(text.String(), `"`), "\"\n")
	}
	quoted := strconv.Quote(value)
	ways := []string{
		value, inJSON(true), inJSON(false), quoted[1 : len(quoted)-1],
		base64.RawStdEncoding.EncodeToString([]byte(value)), base64.RawURLEncoding.EncodeToString([]byte(value)),
	}
	// A unit writes quotes and other characters in ways of its own, but not this.
	if mark := markPattern.FindString(value); mark != "" {
		ways = append(ways, mark)
	}
	searchedMutex.Lock()
	defer searchedMutex.Unlock()
	for _, way := range ways {
		searched[testAround(t)] = append(searched[testAround(t)], []byte(way))
	}
}

// exposesSecrets says that an app has a secret in its entrypoint, its command or its
// health check, so that its unit has it too, and the service that systemd makes from it,
// and what Podman says of its container.
func exposesSecrets(t *testing.T, appID string) {
	t.Helper()
	searchedMutex.Lock()
	defer searchedMutex.Unlock()
	name := appPrefix + appID
	exposing[testAround(t)] = append(exposing[testAround(t)], name+".container", name+".service", "config-of-"+name, "unit-in-container-"+name)
}

// searchForNewSecret does what searchFor says for a command that creates or replaces a
// secret, before it runs.
func searchForNewSecret(t *testing.T, stdin string, args []string) {
	t.Helper()
	if len(args) > 1 && args[0] == "secret" && (args[1] == "create" || args[1] == "replace") && !slices.Contains(args, "--generate") {
		searchFor(t, strings.TrimRight(stdin, "\r\n"))
	}
}

var generatedPattern = regexp.MustCompile(`\b[A-Za-z0-9]{32}\b`)

// checkPrinted looks for the secrets in what a command printed. If it was asked to
// show a new one, that one is a secret from then on.
func checkPrinted(t *testing.T, args []string, r result) {
	t.Helper()
	checkNoSecret(t, strings.Join(args, " "), []byte(r.stdout), []byte(r.stderr))
	if slices.Contains(args, "--show") {
		searchFor(t, generatedPattern.FindString(r.stdout))
	}
}

// checkNoSecret fails the test if one of these texts has a secret of the test. The
// error does not have the secret, because CI shows it.
func checkNoSecret(t *testing.T, where string, texts ...[]byte) {
	t.Helper()
	searchedMutex.Lock()
	secrets := slices.Clone(searched[testAround(t)])
	searchedMutex.Unlock()
	for _, secret := range secrets {
		for _, text := range texts {
			if i := bytes.Index(text, secret); i >= 0 {
				t.Errorf("a secret of the test is in %s, from the byte %d on", where, i)
			}
		}
	}
}

// checkNoSecretIn does the same in every file of a directory, besides the ones that
// stand for the secrets of Podman. If a program that runs gives one another name meanwhile,
// it looks at all of them again, because it can have passed that name already.
func checkNoSecretIn(t *testing.T, dir string) {
	t.Helper()
	searchedMutex.Lock()
	nothing, exposed := len(searched[testAround(t)]) == 0, slices.Clone(exposing[testAround(t)])
	searchedMutex.Unlock()
	if nothing {
		return
	}
	waitUntil(t, "no file of "+dir+" goes away while the test looks for its secrets", func() bool {
		err := filepath.WalkDir(dir, func(path string, file fs.DirEntry, err error) error {
			if err != nil || !file.Type().IsRegular() || strings.HasPrefix(file.Name(), "secret-") || slices.Contains(exposed, file.Name()) {
				return err
			}
			content, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			checkNoSecret(t, path, content)
			return nil
		})
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("could not look for the secrets of the test: %v", err)
		}
		return err == nil
	})
}

// dataOf returns the directory that a command uses for its data, if it says so.
func dataOf(args []string) (string, bool) {
	i := slices.Index(args, "--data")
	if i < 0 || i+1 >= len(args) {
		return "", false
	}
	return args[i+1], true
}
