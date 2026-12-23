package test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// The stand-ins for Podman and systemd know apps as far as the tests without the
// real ones need: the audit log, permissions, answers. What an app really does is
// for the tests with the real Podman.

// digestOfImage is of every image that the stand-in for Podman downloads.
const digestOfImage = "sha256:aa0fa572d0630601cc88d8f42cd617c4703cef2448bef4a1dbfdcd7c64c39e8a"

// askToDownload is how nori begins to ask Podman for an image.
const askToDownload = "--events-backend none pull "

// podmanForApps is the part of the stand-in for Podman that creates and removes apps. A test
// changes what a download does with pull.sh, which has the file with the credentials
// in $4 and the image in $5, and what deleting a volume does with rm-volume.sh. It
// says with image-volumes in which folders the images keep data.
// Every image has the program of nginx.
const podmanForApps = `"` + askToDownload + `--quiet --authfile "*)
	shift 2
	[ -e "$HOME/pull.sh" ] && . "$HOME/pull.sh"
	rm -f "$HOME/images-gone"
	echo 6829467b9c16a1c6e24da47133fdfd63f0a297a39d39e3d642c3454b2d03ceb2 ;;
"image exists "*) [ ! -e "$HOME/images-gone" ] ;;
"image inspect "*)
	folders=$(cat "$HOME/image-volumes" 2>/dev/null || echo null)
	check=
	[ -e "$HOME/image-has-check" ] && check=',"Healthcheck":{"Test":["CMD-SHELL","/of-the-image"]}'
	cat "$HOME/image.json" 2>/dev/null ||
	echo '[{"Digest":"` + digestOfImage + `","Os":"linux","Architecture":"` + runtime.GOARCH + `","Config":{"Entrypoint":["/docker-entrypoint.sh"],"Cmd":["nginx","-g","daemon off;"],"Volumes":'"$folders"'}'"$check"'}]' ;;
"volume ls --format json")
	list=$(cat "$HOME"/volume-* 2>/dev/null | paste -sd, -)
	echo "[$list]" ;;
"volume create --label "*)
	labels=
	while [ "$3" = --label ]; do
		labels="$labels,\"${4%%=*}\":\"${4#*=}\""
		verb=$1 kind=$2; shift 4; set -- "$verb" "$kind" "$@"
	done
	echo "{\"Name\":\"$3\",\"Labels\":{${labels#,}}}" >"$HOME/volume-$3"
	while [ -e "$HOME/volumes-held" ]; do sleep 0.02; done ;;
"volume rm nori-volume-"*)
	[ -e "$HOME/rm-volume.sh" ] && . "$HOME/rm-volume.sh"
	rm "$HOME/volume-$3" ;;
"secret create --replace --label "*)
	[ -e "$HOME/secret.sh" ] && . "$HOME/secret.sh"
	shift 9
	cat >"$HOME/secret-$1" ;;
"secret ls --format {{.Name}}")
	for secret in "$HOME"/secret-*; do
		[ ! -e "$secret" ] || echo "${secret##*/secret-}"
	done ;;
"secret rm --ignore "*)
	shift 3
	for name; do rm -f "$HOME/secret-$name"; done ;;
"info --format json")
	cat "$HOME/info.json" 2>/dev/null || echo '{"host":{"cgroupManager":"systemd","cgroupControllers":["cpu","memory","pids"]}}' ;;
"network ls --format json")
	list=$(cat "$HOME"/network-* 2>/dev/null | paste -sd, -)
	echo "[$list]" ;;
"network create --opt isolate=strict --label "*)
	echo "{\"name\":\"$9\",\"labels\":{\"${6%%=*}\":\"${6#*=}\",\"${8%%=*}\":\"${8#*=}\"},\"options\":{\"isolate\":\"strict\"}}" >"$HOME/network-$9" ;;
"network rm nori-project-"*) rm "$HOME/network-$3" ;;
"container inspect nori-app-"*)
	shift 2
	list= missing=
	for name; do
		unit="$HOME/unit-in-container-$name" check=null
		if [ ! -e "$unit" ]; then
			missing=$name
			continue
		fi
		if grep -q '^PodmanArgs="--health-cmd=' "$unit"; then
			check='{"Test":["CMD","/of-the-app"]}'
		elif [ -e "$HOME/image-check-in-$name" ] && ! grep -qx 'HealthCmd=none' "$unit"; then
			check='{"Test":["CMD-SHELL","/of-the-image"]}'
		fi
		memory=$(cat "$HOME/memory-of-$name" 2>/dev/null || echo 0)
		list="$list,{\"Name\":\"$name\",\"Image\":\"6829467b9c16\",\"HostConfig\":{\"Memory\":$memory},\"Config\":{\"Healthcheck\":$check,$(cat "$HOME/config-of-$name")}}"
	done
	printf '%s\n' "[${list#,}]" # the echo of some shells would change a backslash
	if [ -n "$missing" ]; then
		echo "Error: no such container $missing" >&2
		exit 125
	fi ;;
"healthcheck run nori-app-"*)
	if ! (. "$HOME/check.sh"); then
		echo unhealthy
		exit 1
	fi
	echo healthy >"$HOME/health-of-$3" ;;
"ps --filter label=nori.app --format json")
	list=
	for app in "$HOME"/health-of-*; do
		[ ! -e "$app" ] || list="$list,{\"Names\":[\"${app##*/health-of-}\"],\"Labels\":{\"nori.app\":\"${app##*/health-of-nori-app-}\"},\"Status\":\"Up 3 seconds ($(cat "$app"))\"}"
	done
	echo "[${list#,}]" ;;
"rm --force --ignore --volumes nori-app-"*) ;;`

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
	loaded, err := filepath.Glob(filepath.Join(s.state("loaded"), appPrefix+"*.service"))
	if err != nil {
		return err
	}
	for _, service := range loaded {
		if err := os.Remove(service); err != nil {
			return err
		}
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

// appState is what the stand-in for systemd keeps of an app, with the values that
// the real one gives. It never starts an app again by itself: a test says when.
type appState struct {
	Active   string `json:"active"`
	Sub      string `json:"sub"`
	Restarts int    `json:"restarts"`
	Since    int64  `json:"since"` // when it became active, in microseconds of the monotonic clock
	Job      string `json:"job"`   // number of what systemd still has to do with it, if anything
	ExitCode int    `json:"exit_code"`
}

var stoppedApp = appState{Active: "inactive", Sub: "dead"}

// runningApp is an app that systemd started now, after it did so this many times.
func runningApp(restarts int) appState {
	var now unix.Timespec
	unix.ClockGettime(unix.CLOCK_MONOTONIC, &now) //nolint:errcheck // Linux always has this clock
	return appState{Active: "active", Sub: "running", Restarts: restarts, Since: now.Nano() / 1000}
}

// endedApp is an app that ended by itself this many times, whose service says what
// to do then.
func (s systemd) endedApp(unit string, times, exitCode int) appState {
	content, err := s.loadedUnit(unit)
	if err != nil || !strings.Contains(string(content), "\nRestart=always\n") {
		return appState{Active: "failed", Sub: "failed", ExitCode: exitCode}
	}
	return appState{Active: "activating", Sub: "auto-restart", Restarts: times - 1, ExitCode: exitCode}
}

func (s systemd) appState(unit string) appState {
	state := stoppedApp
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

// failsToRun reports whether a test makes the app of a unit end at once: every one
// whose service has a text.
func (s systemd) failsToRun(unit string) bool {
	text, err := os.ReadFile(s.state("apps-fail"))
	if err != nil {
		return false
	}
	service, err := os.ReadFile(filepath.Join(s.state("loaded"), unit+".service"))
	return err == nil && bytes.Contains(service, text)
}

// countContainer remembers that the app of a unit has one more container.
func (s systemd) countContainer(unit string) error {
	file, err := os.OpenFile(s.state("containers-of-"+unit), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = file.WriteString("+")
	return errors.Join(err, file.Close())
}

// createContainer gives Podman the container of an app, from the service that systemd has
// in memory.
func (s systemd) createContainer(unit string) error {
	service, err := os.ReadFile(filepath.Join(s.state("loaded"), unit+".service"))
	if err != nil {
		return err
	}
	var variables, command []string
	started, _, _ := strings.Cut(string(service), "\n[Install]\n") // which is for systemd, and not for Podman
	for line := range strings.Lines(started) {
		command = append(command, line)
		if quoted, isVariable := strings.CutPrefix(strings.TrimSpace(line), `Environment="`); isVariable {
			variables = append(variables, strings.TrimSuffix(quoted, `"`))
		}
	}
	config, err := json.Marshal(map[string]any{
		"Env": variables, "CreateCommand": command, "Labels": map[string]string{"nori.app": strings.TrimPrefix(unit, appPrefix)},
	})
	if err != nil {
		return err
	}
	if err := s.removeContainer(unit); err != nil {
		return err
	}
	// The container keeps the check of the image from which it was created.
	if _, err := os.Stat(filepath.Join(s.home, "image-has-check")); err == nil {
		if err := os.WriteFile(filepath.Join(s.home, "image-check-in-"+unit), nil, 0o600); err != nil {
			return err
		}
	}
	return errors.Join(
		os.WriteFile(filepath.Join(s.home, "config-of-"+unit), bytes.TrimSuffix(bytes.TrimPrefix(config, []byte("{")), []byte("}")), 0o600),
		os.WriteFile(filepath.Join(s.home, "unit-in-container-"+unit), service, 0o600),
	)
}

// removeContainer removes the container of an app, with what podman update changed in it.
func (s systemd) removeContainer(unit string) error {
	return errors.Join(
		os.RemoveAll(filepath.Join(s.home, "unit-in-container-"+unit)),
		os.RemoveAll(filepath.Join(s.home, "config-of-"+unit)),
		os.RemoveAll(filepath.Join(s.home, "image-check-in-"+unit)),
		os.RemoveAll(filepath.Join(s.home, "memory-of-"+unit)),
	)
}

// containersOf returns how many containers the app with an ID had since it was created,
// without the ones that systemd started again by itself.
func (c *computer) containersOf(id string) int {
	c.t.Helper()
	counted, err := os.ReadFile(c.systemd().state("containers-of-" + appPrefix + id))
	if err != nil {
		c.t.Fatal(err)
	}
	return len(counted)
}

// waitWhile waits as long as a test makes systemd behave in a way.
func (s systemd) waitWhile(behavior string) error {
	for _, err := os.Stat(s.state(behavior)); err == nil; _, err = os.Stat(s.state(behavior)) {
		if err := os.WriteFile(s.state(behavior+"-by"), nil, 0o600); err != nil {
			return err
		}
		time.Sleep(20 * time.Millisecond)
	}
	return nil
}

// makesWait reports whether a behavior that a test chose made a command wait.
func (s systemd) makesWait(behavior string) bool {
	_, err := os.Stat(s.state(behavior + "-by"))
	return err == nil
}

func (s systemd) runForApp(command, unit string) error {
	if about, found := strings.CutPrefix(command, "show --property="); found {
		properties, others, _ := strings.Cut(about, " ")
		return s.showApps(strings.Split(properties, ","), append(strings.Fields(others), unit)...)
	}
	if command == "revert" { // which does nothing for a unit that nobody changed
		return errors.Join(os.RemoveAll(filepath.Join(s.units(), unit+".service")), os.RemoveAll(filepath.Join(s.units(), unit+".service.d")), s.reload())
	}
	// The real one also knows a unit that is gone, for as long as it runs.
	if _, err := s.loadedUnit(unit); err != nil && s.appState(unit).Active == "inactive" {
		return fmt.Errorf("Failed to %s %s.service: Unit %[2]s.service not loaded", command, unit)
	}
	switch command {
	case "start":
		if err := s.waitWhile("starts-held"); err != nil {
			return err
		}
		if s.appState(unit).Active == "active" {
			return nil
		}
		if err := errors.Join(s.countContainer(unit), s.createContainer(unit)); err != nil {
			return err
		}
		if s.failsToRun(unit) {
			return s.keepAppState(unit, s.endedApp(unit, 1, 3))
		}
		return s.keepAppState(unit, runningApp(0))
	case "stop":
		return errors.Join(s.removeContainer(unit), s.keepAppState(unit, stoppedApp))
	case "reset-failed":
		state := s.appState(unit)
		state.Restarts = 0
		return s.keepAppState(unit, state)
	}
	return fmt.Errorf("the stand-in for systemctl does not know %q for an app", command)
}

// showApps prints what the person asks of some units, or of every one that systemd has
// in memory and that a pattern matches.
func (s systemd) showApps(properties []string, units ...string) error {
	var shown []string
	for _, unit := range units {
		unit = strings.TrimSuffix(unit, ".service")
		files, err := filepath.Glob(s.state(unit))
		if err != nil {
			return err
		}
		isPattern := strings.Contains(unit, "*")
		if !isPattern {
			if len(units) == 1 {
				if err := s.waitWhile("checks-held"); err != nil {
					return err
				}
				if s.appState(unit).Active == "inactive" {
					if err := s.waitWhile("checks-of-stopped-held"); err != nil {
						return err
					}
				}
			}
			files = []string{s.state(unit)}
		}
		for _, file := range files {
			state := s.appState(filepath.Base(file))
			if isPattern && state.Active == "inactive" && state.Job == "" {
				continue
			}
			text, err := s.propertiesOf(filepath.Base(file), state, properties)
			if err != nil {
				return err
			}
			shown = append(shown, text)
		}
	}
	fmt.Print(strings.Join(shown, "\n"))
	return nil
}

func (s systemd) propertiesOf(unit string, state appState, properties []string) (string, error) {
	fragment := "/run/user/1000/systemd/generator/" + unit + ".service"
	if _, err := os.Lstat(filepath.Join(s.units(), unit+".service")); err == nil {
		fragment = filepath.Join(s.units(), unit+".service")
	} else if _, err := s.loadedUnit(unit); err != nil {
		fragment = ""
	}
	// Fedora has this one, for every service.
	additions := []string{"/usr/lib/systemd/user/service.d/10-timeout-abort.conf"}
	found, err := filepath.Glob(filepath.Join(s.units(), unit+".service.d", "*.conf"))
	if err != nil {
		return "", err
	}
	var text strings.Builder
	for _, property := range properties {
		value, known := map[string]string{
			"Id": unit + ".service", "ActiveState": state.Active, "SubState": state.Sub, "Job": state.Job,
			"NRestarts": strconv.Itoa(state.Restarts), "ExecMainStatus": strconv.Itoa(state.ExitCode),
			"ActiveEnterTimestampMonotonic": strconv.FormatInt(state.Since, 10),
			"FragmentPath":                  fragment, "DropInPaths": strings.Join(append(additions, found...), " "),
		}[property]
		if !known {
			return "", fmt.Errorf("the stand-in for systemctl does not know the property %s of an app", property)
		}
		fmt.Fprintf(&text, "%s=%s\n", property, value)
	}
	return text.String(), nil
}

// makesSystemd changes how the stand-in for systemd behaves, until the test calls
// undo.
func (c *computer) makesSystemd(behavior string) (undo func()) {
	c.t.Helper()
	path := c.systemd().state(behavior)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		c.t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		c.t.Fatal(err)
	}
	return func() {
		c.t.Helper()
		if err := os.Remove(path); err != nil {
			c.t.Fatal(err)
		}
	}
}

// failsToRunApps makes every app that starts from now on end at once.
func (c *computer) failsToRunApps() {
	c.t.Helper()
	c.failsToRunAppsWith("")
}

// failsToRunAppsWith is failsToRunApps for the ones that have a text in their unit,
// such as a variable.
func (c *computer) failsToRunAppsWith(text string) {
	c.t.Helper()
	c.makesSystemd("apps-fail")
	if err := os.WriteFile(c.systemd().state("apps-fail"), []byte(text), 0o600); err != nil {
		c.t.Fatal(err)
	}
}

// holdsStarts makes every start of an app wait until the test calls release.
func (c *computer) holdsStarts() (release func()) {
	c.t.Helper()
	return c.makesSystemd("starts-held")
}

// holdsChecks makes nori wait to learn whether an app runs until the test calls
// release.
func (c *computer) holdsChecks() (release func()) {
	c.t.Helper()
	return c.makesSystemd("checks-held")
}

// runsAppsAgain undoes failsToRunApps, for the next time that an app starts.
func (c *computer) runsAppsAgain() {
	c.t.Helper()
	if err := os.Remove(c.systemd().state("apps-fail")); err != nil {
		c.t.Fatal(err)
	}
}

// endsApp makes the app with an ID end by itself for the nth time.
func (c *computer) endsApp(id string, times int) {
	c.t.Helper()
	s := c.systemd()
	if err := s.keepAppState(appPrefix+id, s.endedApp(appPrefix+id, times, 1)); err != nil {
		c.t.Fatal(err)
	}
}

// startsAppAgain is when systemd starts the app with an ID again, after it ended by
// itself for the nth time.
func (c *computer) startsAppAgain(id string, times int) {
	c.t.Helper()
	if err := c.systemd().keepAppState(appPrefix+id, runningApp(times)); err != nil {
		c.t.Fatal(err)
	}
}

// losesApp leaves the app with an ID as it is right after its machine started again,
// before systemd starts anything.
func (c *computer) losesApp(id string) {
	c.t.Helper()
	if err := c.systemd().keepAppState(appPrefix+id, stoppedApp); err != nil {
		c.t.Fatal(err)
	}
}

// queuesApp leaves the app with an ID as it is while its machine starts, and systemd
// first starts the ones that come before it.
func (c *computer) queuesApp(id string) {
	c.t.Helper()
	state := stoppedApp
	state.Job = "42"
	if err := c.systemd().keepAppState(appPrefix+id, state); err != nil {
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

// downloadsVersion makes every image that Podman downloads from now on have a digest
// and an architecture.
func (c *computer) downloadsVersion(digest, architecture string) {
	c.t.Helper()
	image := fmt.Sprintf(`[{"Digest":%q,"Os":"linux","Architecture":%q,"Config":{"Volumes":null}}]`, digest, architecture)
	if err := os.WriteFile(filepath.Join(c.home, "image.json"), []byte(image), 0o600); err != nil {
		c.t.Fatal(err)
	}
}

// downloaded returns the images that nori asked Podman to download, in order.
func (c *computer) downloaded() []string {
	c.t.Helper()
	var images []string
	for _, asked := range c.askedOfPodman() {
		if image, found := strings.CutPrefix(asked, askToDownload+"--quiet --authfile /proc/self/fd/3 "); found {
			images = append(images, image)
		}
	}
	return images
}

// downloads returns how many times nori asked Podman to download an image.
func (c *computer) downloads() int {
	c.t.Helper()
	return len(c.downloaded())
}

// checksAppsWith runs a script for each health check of an app that nori asks for. The
// check passes if the script ends well.
func (c *computer) checksAppsWith(script string) {
	c.t.Helper()
	c.keepsFile("check.sh", script)
}

// findsApp makes Podman say from now on what its own checks found of the app with an ID:
// healthy, unhealthy, or starting if none passed yet.
func (c *computer) findsApp(id, health string) {
	c.t.Helper()
	c.keepsFile("health-of-"+appPrefix+id, health)
}

// hasImagesWithACheck gives a health check to every image.
func (c *computer) hasImagesWithACheck() {
	c.t.Helper()
	c.keepsFile("image-has-check", "")
}

// checks returns how many times nori asked Podman to check an app.
func (c *computer) checks() int {
	c.t.Helper()
	times := 0
	for _, asked := range c.askedOfPodman() {
		if strings.HasPrefix(asked, "healthcheck run ") {
			times++
		}
	}
	return times
}

// keepsFile gives the stand-ins of the computer a file, as a whole.
func (c *computer) keepsFile(name, content string) {
	c.t.Helper()
	path := filepath.Join(c.home, name)
	if err := os.WriteFile(path+".new", []byte(content), 0o600); err != nil {
		c.t.Fatal(err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		c.t.Fatal(err)
	}
}

// holdsVolumes makes Podman wait after it creates a volume, until release.
func (c *computer) holdsVolumes() (release func()) {
	c.t.Helper()
	held := filepath.Join(c.home, "volumes-held")
	if err := os.WriteFile(held, nil, 0o600); err != nil {
		c.t.Fatal(err)
	}
	return func() {
		if err := os.Remove(held); err != nil {
			c.t.Error(err)
		}
	}
}

// deletesVolumesWith runs a script each time that Podman deletes a volume.
func (c *computer) deletesVolumesWith(script string) {
	c.t.Helper()
	if err := os.WriteFile(filepath.Join(c.home, "rm-volume.sh"), []byte(script), 0o600); err != nil {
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

// keepsDataIn makes every image that Podman downloads declare a volume for these
// folders.
func (c *computer) keepsDataIn(folders ...string) {
	c.t.Helper()
	declared := map[string]struct{}{}
	for _, folder := range folders {
		declared[folder] = struct{}{}
	}
	content, err := json.Marshal(declared)
	if err != nil {
		c.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(c.home, "image-volumes"), content, 0o600); err != nil {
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

// leavesUnitUnfinished leaves what an agent leaves that is killed while it writes the
// unit of the app with an ID.
func (c *computer) leavesUnitUnfinished(id string) {
	c.t.Helper()
	if err := os.WriteFile(filepath.Join(c.systemd().quadlets(), appPrefix+id+".container-1662682173"), []byte("[Unit]\n"), 0o600); err != nil {
		c.t.Fatal(err)
	}
}

// traces returns what Nori created on the computer for its apps: units, networks,
// secrets and the folders of their files.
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
	files, err := filepath.Glob(filepath.Join(c.home, ".local", "share", "nori-apps", "*"))
	if err != nil {
		c.t.Fatal(err)
	}
	found = append(found, files...)
	for _, unit := range units {
		found = append(found, unit.Name())
	}
	slices.Sort(found)
	return found
}
