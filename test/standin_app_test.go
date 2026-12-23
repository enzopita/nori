package test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// The stand-ins for Podman and systemd know apps as far as the tests without the
// real ones need: the audit log, permissions, answers. What an app really does is
// for the tests with the real Podman.

// digestOfImage is of every image that the stand-in for Podman downloads.
const digestOfImage = "sha256:aa0fa572d0630601cc88d8f42cd617c4703cef2448bef4a1dbfdcd7c64c39e8a"

// podmanForApps is the part of the stand-in for Podman that creates apps. A test
// changes what a download does with pull.sh, which has the file with the credentials
// in $4 and the image in $5.
const podmanForApps = `"pull --quiet --authfile "*)
	[ -e "$HOME/pull.sh" ] && . "$HOME/pull.sh"
	echo 6829467b9c16a1c6e24da47133fdfd63f0a297a39d39e3d642c3454b2d03ceb2 ;;
"image inspect "*)
	echo '[{"Digest":"` + digestOfImage + `","Os":"linux","Architecture":"` + runtime.GOARCH + `","Config":{"Volumes":null}}]' ;;
"secret create --replace --label "*)
	[ -e "$HOME/secret.sh" ] && . "$HOME/secret.sh"
	shift 9
	cat >"$HOME/secret-$1" ;;
"secret rm --ignore "*)
	shift 3
	for name; do rm -f "$HOME/secret-$name"; done ;;
"volume ls --format json") echo "[]" ;;
"network ls --format json")
	list=$(cat "$HOME"/network-* 2>/dev/null | paste -sd, -)
	echo "[$list]" ;;
"network rm "*) rm -f "$HOME/network-$3" ;;
"network create --opt isolate=strict --label "*)
	echo "{\"name\":\"$9\",\"labels\":{\"${6%%=*}\":\"${6#*=}\",\"${8%%=*}\":\"${8#*=}\"},\"options\":{\"isolate\":\"strict\"}}" >"$HOME/network-$9" ;;`

// appPrefix is how the names of what Nori creates for an app begin.
const appPrefix = "nori-app-"

// quadlets is where a user puts the units of containers.
func (s systemd) quadlets() string { return filepath.Join(s.home, ".config", "containers", "systemd") }

// reloadApps reads the units of the apps, as Quadlet does.
func (s systemd) reloadApps() error {
	units, err := filepath.Glob(filepath.Join(s.quadlets(), appPrefix+"*.container"))
	if err != nil {
		return err
	}
	for _, unit := range units {
		content, err := os.ReadFile(unit)
		if err != nil {
			return err
		}
		name := strings.TrimSuffix(filepath.Base(unit), ".container")
		if err := os.WriteFile(filepath.Join(s.state("loaded"), name+".service"), content, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// appState is what the stand-in for systemd keeps of an app.
type appState struct {
	Active   string `json:"active"`
	ExitCode int    `json:"exit_code"`
}

func (s systemd) appState(unit string) appState {
	state := appState{Active: "inactive"}
	if content, err := os.ReadFile(s.state(unit)); err == nil {
		json.Unmarshal(content, &state) //nolint:errcheck // only the function below writes it
	}
	return state
}

func (s systemd) keepAppState(unit string, state appState) error {
	content, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return os.WriteFile(s.state(unit), content, 0o600)
}

func (s systemd) runForApp(command, unit string) error {
	switch command {
	case "start":
		if _, err := os.Stat(filepath.Join(s.state("loaded"), unit+".service")); err != nil {
			return fmt.Errorf("Failed to start %s.service: Unit %[1]s.service not found", unit)
		}
		state := appState{Active: "active"}
		if _, err := os.Stat(s.state("apps-fail")); err == nil {
			state = appState{Active: "failed", ExitCode: 3}
		}
		return s.keepAppState(unit, state)
	case "stop":
		if s.appState(unit).Active != "active" {
			return nil
		}
		return s.keepAppState(unit, appState{Active: "inactive"})
	case "show --property=ActiveState,InvocationID,ExecMainStatus":
		state := s.appState(unit)
		fmt.Printf("ExecMainStatus=%d\nActiveState=%s\nInvocationID=1\n", state.ExitCode, state.Active)
		return nil
	case "show --property=Id,ActiveState":
		files, err := filepath.Glob(s.state(unit)) // it is a pattern
		if err != nil {
			return err
		}
		var shown []string
		for _, file := range files {
			if state := s.appState(filepath.Base(file)); state.Active != "inactive" {
				shown = append(shown, fmt.Sprintf("Id=%s.service\nActiveState=%s\n", filepath.Base(file), state.Active))
			}
		}
		fmt.Print(strings.Join(shown, "\n"))
		return nil
	}
	return fmt.Errorf("the stand-in for systemctl does not know %q for an app", command)
}

// failsToRunApps makes every app that starts from now on end at once.
func (c *computer) failsToRunApps() {
	c.t.Helper()
	if err := os.MkdirAll(filepath.Dir(c.systemd().state("apps-fail")), 0o700); err != nil {
		c.t.Fatal(err)
	}
	if err := os.WriteFile(c.systemd().state("apps-fail"), nil, 0o600); err != nil {
		c.t.Fatal(err)
	}
}

// endsApp makes the app with an ID end by itself.
func (c *computer) endsApp(id string) {
	c.t.Helper()
	if err := c.systemd().keepAppState(appPrefix+id, appState{Active: "failed", ExitCode: 1}); err != nil {
		c.t.Fatal(err)
	}
}

// pullsWith runs a script each time that Podman downloads an image.
func (c *computer) pullsWith(script string) {
	c.t.Helper()
	if err := os.WriteFile(filepath.Join(c.home, "pull.sh"), []byte(script), 0o600); err != nil {
		c.t.Fatal(err)
	}
}

// keepsSecretsWith runs a script each time that Podman creates a secret.
func (c *computer) keepsSecretsWith(script string) {
	c.t.Helper()
	if err := os.WriteFile(filepath.Join(c.home, "secret.sh"), []byte(script), 0o600); err != nil {
		c.t.Fatal(err)
	}
}

// secretsOfPodman returns the names of the secrets that Podman has.
func (c *computer) secretsOfPodman() []string {
	c.t.Helper()
	found, err := filepath.Glob(filepath.Join(c.home, "secret-*"))
	if err != nil {
		c.t.Fatal(err)
	}
	return found
}

// hasReady reports whether an app of the computer became ready, which is when Nori
// makes its unit start with the machine.
func (c *computer) hasReady(appID string) bool {
	c.t.Helper()
	unit, err := os.ReadFile(filepath.Join(c.systemd().quadlets(), appPrefix+appID+".container"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		c.t.Fatal(err)
	}
	return strings.Contains(string(unit), "\n[Install]\n")
}

// authFile is what Podman reads the credential of a user of a registry from, as
// containers-auth.json(5) describes it.
func authFile(registry, user, password string) string {
	return `{"auths":{"` + registry + `":{"auth":"` + base64.StdEncoding.EncodeToString([]byte(user+":"+password)) + `"}}}`
}

// hasPrivateImages makes the images of a registry private: only a user of it can
// download them. The images of the others are public, and Podman fails if it gets a
// credential for them.
func (c *computer) hasPrivateImages(registry, user, password string) {
	c.t.Helper()
	c.pullsWith(`case "$5" in
"` + registry + `"/*)
	if [ "$(cat "$4")" != '` + authFile(registry, user, password) + `' ]; then
		echo 'Error: unable to copy from source: reading manifest 1 in site: unauthorized' >&2; exit 125
	fi ;;
*)
	if grep -q '"auth":' "$4"; then echo "Error: a credential was given for another registry" >&2; exit 125; fi ;;
esac`)
}

// traces returns what Nori created on the computer for its apps: units, networks
// and secrets.
func (c *computer) traces() []string {
	c.t.Helper()
	units, err := os.ReadDir(c.systemd().quadlets())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		c.t.Fatal(err)
	}
	found, err := filepath.Glob(filepath.Join(c.home, "network-*"))
	if err != nil {
		c.t.Fatal(err)
	}
	found = append(found, c.secretsOfPodman()...)
	for _, unit := range units {
		found = append(found, unit.Name())
	}
	slices.Sort(found)
	return found
}
