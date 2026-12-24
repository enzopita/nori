package test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// The stand-ins for Podman and systemd know apps as far as the tests without the
// real ones need: the audit log, permissions, answers. What an app really does is
// for the tests with the real Podman.

// podmanForApps is the part of the stand-in for Podman that creates and removes apps, with
// their volumes. What it lists of a volume is in a file, and the data in a folder of
// volumes/, as Podman has them apart. A test changes what deleting a volume does with
// rm-volume.sh.
const podmanForApps = `"volume ls --format json")
	list=$(cat "$HOME"/volume-* 2>/dev/null | paste -sd, -)
	echo "[$list]" ;;
"volume create --label "*)
	labels=
	while [ "$3" = --label ]; do
		labels="$labels,\"${4%%=*}\":\"${4#*=}\""
		verb=$1 kind=$2; shift 4; set -- "$verb" "$kind" "$@"
	done
	mkdir -p "$HOME/volumes/$3/_data"
	echo "{\"Name\":\"$3\",\"Labels\":{${labels#,}}}" >"$HOME/volume-$3"
	while [ -e "$HOME/volumes-held" ]; do sleep 0.02; done ;;
"volume rm nori-volume-"*)
	[ -e "$HOME/rm-volume.sh" ] && . "$HOME/rm-volume.sh"
	rm "$HOME/volume-$3" && rm -r "$HOME/volumes/$3" ;;
"secret create --replace --label "*)
	[ -e "$HOME/secret.sh" ] && . "$HOME/secret.sh"
	shift 9
	cat >"$HOME/secret-$1" ;;
"secret ls --format {{.Name}}")
	while [ -e "$HOME/ls-secret-held" ]; do touch "$HOME/ls-secret-waits"; sleep 0.02; done
	for secret in "$HOME"/secret-*; do
		[ ! -e "$secret" ] || echo "${secret##*/secret-}"
	done ;;
"secret rm --ignore "*)
	[ -e "$HOME/rm-secret.sh" ] && . "$HOME/rm-secret.sh"
	shift 3
	for name; do rm -f "$HOME/secret-$name"; done
	while [ -e "$HOME/rm-secret-held" ]; do touch "$HOME/rm-secret-waits"; sleep 0.02; done ;;
"info --format json")
	cat "$HOME/info.json" 2>/dev/null || echo '{"host":{"cgroupManager":"systemd","cgroupControllers":["cpu","memory","pids"]}}' ;;
"info --format {{.Store.VolumePath}}") echo "$HOME/volumes" ;;
"info --format {{.Store.GraphRoot}}/{{.Store.GraphDriverName}}")
	echo "$HOME/overlay" ;;
"network ls --format json")
	list=$(cat "$HOME"/network-* 2>/dev/null | paste -sd, -)
	echo "[$list]" ;;
"network create --opt isolate=strict --label "*)
	echo "{\"name\":\"$9\",\"labels\":{\"${6%%=*}\":\"${6#*=}\",\"${8%%=*}\":\"${8#*=}\"},\"options\":{\"isolate\":\"strict\"}}" >"$HOME/network-$9" ;;
"network rm nori-project-"*) rm "$HOME/network-$3" ;;
"container inspect nori-app-"*)
	while [ -e "$HOME/inspect-held" ]; do touch "$HOME/inspect-waits"; sleep 0.02; done
	shift 2
	list= missing=
	for name; do
		unit="$HOME/unit-in-container-$name" check=null
		if [ ! -e "$unit" ] || [ -e "$HOME/container-is-gone" ]; then
			missing=$name
			continue
		fi
		if grep -q '^PodmanArgs="--health-cmd=' "$unit"; then
			seconds=$(sed -n 's/^HealthTimeout=\([0-9]*\)s$/\1/p' "$unit")
			check="{\"Test\":[\"CMD\",\"/of-the-app\"],\"Timeout\":${seconds:-30}000000000}"
		elif [ -e "$HOME/image-check-in-$name" ] && ! grep -qx 'HealthCmd=none' "$unit"; then
			check='{"Test":["CMD-SHELL","/of-the-image"]}'
		fi
		memory=$(cat "$HOME/memory-of-$name" 2>/dev/null || echo 0)
		image=$(sed -n 's/^Label=nori.image=//p' "$unit")
		list="$list,{\"Name\":\"$name\",\"Image\":\"$image\",\"HostConfig\":{\"Memory\":$memory},\"Config\":{\"Healthcheck\":$check,$(cat "$HOME/config-of-$name")}}"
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
"ps --all --filter name=^nori-app-"*)
	name=${4#name=^} name=${name%$}
	if [ ! -e "$HOME/unit-in-container-$name" ]; then
		echo "[]"
	elif code=$(cat "$HOME/exit-code-of-$name" 2>/dev/null); then
		echo "[{\"Names\":[\"$name\"],\"State\":\"exited\",\"Exited\":true,\"ExitCode\":$code}]"
	else
		echo "[{\"Names\":[\"$name\"],\"State\":\"running\",\"Exited\":false,\"ExitCode\":0}]"
	fi ;;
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
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) { // Quadlet goes on with the others too
			continue
		}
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

// isJob reports whether a unit runs a container once.
func (s systemd) isJob(unit string) bool {
	content, err := s.loadedUnit(unit)
	return err == nil && strings.Contains(string(content), "\nRestart=no\n")
}

// endJob ends the container of a job by itself. Podman keeps the container only if its
// unit says so, and systemd remembers that the job ended well only if its unit says so.
func (s systemd) endJob(unit string, exitCode int) error {
	content, err := s.loadedUnit(unit)
	if err != nil {
		return err
	}
	if strings.Contains(string(content), "\nPodmanArgs=--rm=false\n") {
		err = os.WriteFile(filepath.Join(s.home, "exit-code-of-"+unit), []byte(strconv.Itoa(exitCode)), 0o600)
	} else {
		err = s.removeContainer(unit)
	}
	if err != nil {
		return err
	}
	if _, err := os.Stat(s.state("ends-unseen")); err == nil {
		exitCode = 0
	}
	if exitCode != 0 {
		return errors.Join(s.removeContainer(unit), s.keepAppState(unit, appState{Active: "failed", Sub: "failed", ExitCode: exitCode}))
	}
	if !strings.Contains(string(content), "\nRemainAfterExit=yes\n") {
		return errors.Join(s.removeContainer(unit), s.keepAppState(unit, stoppedApp))
	}
	state := runningApp(0)
	state.Sub = "exited"
	return s.keepAppState(unit, state)
}

func (s systemd) appState(unit string) appState {
	state := stoppedApp
	if content, err := os.ReadFile(s.state(unit)); err == nil {
		json.Unmarshal(content, &state) //nolint:errcheck // only the function below writes it
	}
	return state
}

// keepAppState replaces the state of an app at once. An agent can ask for it at any moment,
// and would take a file that is still empty for an app that something stopped.
func (s systemd) keepAppState(unit string, state appState) error {
	content, err := json.Marshal(state)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(s.state(""), "new-state-") // a name that no pattern for apps matches
	if err != nil {
		return err
	}
	if _, err := file.Write(content); err != nil {
		return errors.Join(err, file.Close())
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), s.state(unit))
}

// failsToRun reports whether a test makes the app of a unit end at once: every one
// whose service has a text.
func (s systemd) failsToRun(unit string) bool {
	text, err := os.ReadFile(s.state("apps-fail"))
	if err != nil {
		return false
	}
	service, err := s.loadedUnit(unit)
	return err == nil && bytes.Contains(service, text)
}

// startApp starts the container of the app of a unit. If a start of the unit goes on
// already, systemd begins no other one, and whoever asks waits for that one, also if the
// one who asked first is gone.
func (s systemd) startApp(unit string) error {
	if err := s.count("starts-asked-of-" + unit); err != nil {
		return err
	}
	// What went on when the machine restarted ended with it.
	file, err := os.OpenFile(s.state("start-of-"+unit+"-since-"+s.started()), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	err = unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) {
		return unix.Flock(int(file.Fd()), unix.LOCK_SH)
	}
	if err != nil {
		return err
	}
	if err := s.waitWhile("starts-held"); err != nil {
		return err
	}
	if s.appState(unit).Active == "active" {
		return nil
	}
	if err := errors.Join(s.count("containers-of-"+unit), s.createContainer(unit)); err != nil {
		return err
	}
	if s.failsToRun(unit) || !s.hasImageOf(unit) {
		if s.isJob(unit) {
			return s.endJob(unit, 3)
		}
		return s.keepAppState(unit, s.endedApp(unit, 1, 3))
	}
	if _, err := os.Stat(s.state("jobs-held")); err != nil && s.isJob(unit) {
		return s.endJob(unit, 0)
	}
	if err := s.keepAppState(unit, runningApp(0)); err != nil {
		return err
	}
	return s.waitWhile("answers-held")
}

// count remembers that something happened once more.
func (s systemd) count(what string) error {
	file, err := os.OpenFile(s.state(what), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = file.WriteString("+")
	return errors.Join(err, file.Close())
}

// counted returns how many times something happened, according to count.
func (c *computer) counted(what string) int {
	c.t.Helper()
	counted, err := os.ReadFile(c.systemd().state(what))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		c.t.Fatal(err)
	}
	return len(counted)
}

// createContainer gives Podman the container of an app, from the service that systemd has
// in memory.
func (s systemd) createContainer(unit string) error {
	service, err := s.loadedUnit(unit)
	if err != nil {
		return err
	}
	var variables, command, arguments []string
	started, _, _ := strings.Cut(string(service), "\n[Install]\n") // which is for systemd, and not for Podman
	for line := range strings.Lines(started) {
		if words, isExec := strings.CutPrefix(line, "Exec="); isExec { // each one is a word of the command
			arguments = strings.Fields(words)
			command = append(command, arguments...)
			continue
		}
		command = append(command, line)
		if quoted, isVariable := strings.CutPrefix(strings.TrimSpace(line), `Environment="`); isVariable {
			variables = append(variables, strings.TrimSuffix(quoted, `"`))
		}
	}
	// Quadlet writes the same options in another order each time that it reads a unit.
	rand.Shuffle(len(command), func(i, j int) { command[i], command[j] = command[j], command[i] })
	config, err := json.Marshal(map[string]any{
		"Env": variables, "Cmd": arguments, "CreateCommand": command, "Labels": map[string]string{"nori.app": strings.TrimPrefix(unit, appPrefix)},
	})
	if err != nil {
		return err
	}
	if err := s.removeContainer(unit); err != nil {
		return err
	}
	// The container keeps the check of the image from which it was created.
	if s.imageOfHasCheck(service) {
		if err := os.WriteFile(filepath.Join(s.home, "image-check-in-"+unit), nil, 0o600); err != nil {
			return err
		}
	}
	return errors.Join(
		os.WriteFile(filepath.Join(s.home, "config-of-"+unit), bytes.TrimSuffix(bytes.TrimPrefix(config, []byte("{")), []byte("}")), 0o600),
		os.WriteFile(filepath.Join(s.home, "unit-in-container-"+unit), service, 0o600),
	)
}

// imageOfHasCheck reports whether the image that a unit names has a health check.
func (s systemd) imageOfHasCheck(unit []byte) bool {
	_, label, _ := strings.Cut(string(unit), "\nLabel=nori.image=")
	id, _, _ := strings.Cut(label, "\n")
	version, err := os.ReadFile(filepath.Join(s.home, "images", id, "version"))
	return err == nil && bytes.Contains(version, []byte(`"Healthcheck"`))
}

// removeContainer removes the container of an app, with what podman update changed in it.
func (s systemd) removeContainer(unit string) error {
	return errors.Join(
		os.RemoveAll(filepath.Join(s.home, "unit-in-container-"+unit)),
		os.RemoveAll(filepath.Join(s.home, "config-of-"+unit)),
		os.RemoveAll(filepath.Join(s.home, "image-check-in-"+unit)),
		os.RemoveAll(filepath.Join(s.home, "memory-of-"+unit)),
		os.RemoveAll(filepath.Join(s.home, "exit-code-of-"+unit)),
	)
}

// containersOf returns how many containers the app with an ID had since it was created,
// without the ones that systemd started again by itself.
func (c *computer) containersOf(id string) int {
	c.t.Helper()
	return c.counted("containers-of-" + appPrefix + id)
}

// lifeOfApp is what an app did until now.
type lifeOfApp struct {
	containers int // as containersOf returns them
	state      appState
}

// livesOfApps returns the ones of every app that had a container, by its unit.
func (c *computer) livesOfApps() map[string]lifeOfApp {
	c.t.Helper()
	const prefix = "containers-of-"
	counts, err := filepath.Glob(c.systemd().state(prefix + "*"))
	if err != nil {
		c.t.Fatal(err)
	}
	lives := map[string]lifeOfApp{}
	for _, count := range counts {
		unit := strings.TrimPrefix(filepath.Base(count), prefix)
		lives[unit] = lifeOfApp{c.counted(prefix + unit), c.systemd().appState(unit)}
	}
	return lives
}

// waitForStarts waits until nori asked systemd so many times to start the app with an ID.
func (c *computer) waitForStarts(id string, times int) {
	c.t.Helper()
	waitUntil(c.t, fmt.Sprintf("nori asks systemd %d times to start the app", times), func() bool {
		return c.counted("starts-asked-of-"+appPrefix+id) == times
	})
}

// waitWhile waits as long as a test makes systemd behave in a way. If the machine
// restarts meanwhile, what waited ends with it.
func (s systemd) waitWhile(behavior string) error {
	before := s.started()
	for _, err := os.Stat(s.state(behavior)); err == nil; _, err = os.Stat(s.state(behavior)) {
		if err := os.WriteFile(s.state(behavior+"-by"), nil, 0o600); err != nil {
			return err
		}
		time.Sleep(20 * time.Millisecond)
	}
	if s.started() != before {
		return errors.New("the machine restarted")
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
		if _, err := os.Stat(s.state("starts-fail")); err == nil {
			return fmt.Errorf("Failed to start %s.service: Connection timed out", unit)
		}
		return s.startApp(unit)
	case "stop":
		if err := s.waitWhile("stops-held"); err != nil {
			return err
		}
		if _, err := os.Stat(s.state("stops-fail")); err == nil {
			return fmt.Errorf("Job for %s.service canceled", unit)
		}
		return errors.Join(s.removeContainer(unit), s.keepAppState(unit, s.stateOnceStopped(unit)))
	case "reset-failed":
		state := s.appState(unit)
		if state.Active == "failed" {
			state = stoppedApp
		}
		state.Restarts = 0
		return s.keepAppState(unit, state)
	}
	return fmt.Errorf("the stand-in for systemctl does not know %q for an app", command)
}

// stateOnceStopped is how an app is after systemd stopped it. It failed if it ran and did not
// end with 0, and that stays until it starts again or someone asks to forget it.
func (s systemd) stateOnceStopped(unit string) appState {
	state := s.appState(unit)
	code, err := os.ReadFile(s.state("stopped-apps-end-with"))
	if state.Active == "failed" {
		return state
	}
	if err != nil || state.Active != "active" || state.Sub == "exited" {
		return stoppedApp
	}
	exitCode, err := strconv.Atoi(string(code))
	if err != nil {
		return stoppedApp
	}
	return appState{Active: "failed", Sub: "failed", Restarts: state.Restarts, ExitCode: exitCode}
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
				if _, err := os.Stat(s.state("checks-fail")); err == nil {
					return fmt.Errorf("Failed to get properties of %s.service: Connection timed out", unit)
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
	if len(units) > 1 {
		if err := s.holdLook(); err != nil {
			return err
		}
	}
	fmt.Print(strings.Join(shown, "\n"))
	return nil
}

// holdLook makes whoever looks at the apps first after holdsNextLook wait to see what
// systemd found. The ones who look later do not wait.
func (s systemd) holdLook() error {
	err := os.Rename(s.state("next-look-held"), s.state("look-held"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.waitWhile("look-held")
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
	loaded := "loaded"
	if _, err := s.loadedUnit(unit); err != nil {
		loaded = "not-found"
	}
	restart := "always"
	if s.isJob(unit) {
		restart = "no"
	}
	var text strings.Builder
	for _, property := range properties {
		value, known := map[string]string{
			"Restart": restart, "LoadState": loaded,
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

// holdsJobs makes every job that starts from now on run until the test ends it, or until the
// test calls release. Without this, a job ends well at once.
func (c *computer) holdsJobs() (release func()) {
	c.t.Helper()
	return c.makesSystemd("jobs-held")
}

// endsJob makes the job with an ID end by itself.
func (c *computer) endsJob(id string, exitCode int) {
	c.t.Helper()
	if err := c.systemd().endJob(appPrefix+id, exitCode); err != nil {
		c.t.Fatal(err)
	}
}

// endsJobWithoutContainer is endsJob for one that ends well while something removes its
// container.
func (c *computer) endsJobWithoutContainer(id string) {
	c.t.Helper()
	s := c.systemd()
	if err := errors.Join(s.removeContainer(appPrefix+id), s.keepAppState(appPrefix+id, appState{Active: "active", Sub: "exited"})); err != nil {
		c.t.Fatal(err)
	}
}

// endsJobsUnseen makes systemd say that every job ended well, whatever its exit code is. The
// real one does that if the container ends before systemd hears which program stands for it:
// it has only the exit code of the podman that started the container.
func (c *computer) endsJobsUnseen() {
	c.t.Helper()
	c.makesSystemd("ends-unseen")
}

// endsStoppedAppsWith gives an exit code to every app that systemd stops from now on. Without
// this, it is 0. Many programs end with 143, and one that ignores the signal with 137.
func (c *computer) endsStoppedAppsWith(exitCode int) {
	c.t.Helper()
	c.keepsFile("systemd/stopped-apps-end-with", strconv.Itoa(exitCode))
}

// holdsStarts makes every start of an app wait until the test calls release.
func (c *computer) holdsStarts() (release func()) {
	c.t.Helper()
	return c.makesSystemd("starts-held")
}

// holdsAnswers makes systemd not say that it started an app, which runs, until the test calls
// release.
func (c *computer) holdsAnswers() (release func()) {
	c.t.Helper()
	return c.makesSystemd("answers-held")
}

// holdsChecks makes nori wait to learn whether an app runs until the test calls
// release.
func (c *computer) holdsChecks() (release func()) {
	c.t.Helper()
	return c.makesSystemd("checks-held")
}

// holdsNextLook makes the machine answer late the next time that the server asks how its apps
// are: with how they were then, once the test calls release. The server does not wait for more
// than 5 seconds.
func (c *computer) holdsNextLook() (release func()) {
	c.t.Helper()
	c.makesSystemd("next-look-held")
	return func() {
		c.t.Helper()
		if err := os.Remove(c.systemd().state("look-held")); err != nil {
			c.t.Fatal(err)
		}
	}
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

// givesUpApp makes the app with an ID end by itself for the last time: systemd does not
// start it again.
func (c *computer) givesUpApp(id string) {
	c.t.Helper()
	if err := c.systemd().keepAppState(appPrefix+id, appState{Active: "failed", Sub: "failed", ExitCode: 125}); err != nil {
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

// restartsMachine does what happens to the apps when the machine restarts, while its
// agent does not run: they all end, and systemd starts the ones that start with it. What
// waits until the test calls release ends before that, and does nothing.
func (c *computer) restartsMachine(release func()) {
	c.t.Helper()
	s := c.systemd()
	c.keepsFile("systemd/started", strconv.FormatInt(runningApp(0).Since, 10))
	release()
	if err := s.reload(); err != nil {
		c.t.Fatal(err)
	}
	loaded, err := filepath.Glob(filepath.Join(s.state("loaded"), appPrefix+"*.service"))
	if err != nil {
		c.t.Fatal(err)
	}
	for _, service := range loaded {
		id := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(service), appPrefix), ".service")
		c.losesApp(id)
		if !c.startsWithMachine(id) {
			continue
		}
		if err := s.runForApp("start", appPrefix+id); err != nil {
			c.t.Fatal(err)
		}
	}
}

// ranFor makes the container of the app with an ID run for some time already. If the time is
// negative, it only begins after that long.
func (c *computer) ranFor(id string, ran time.Duration) {
	c.t.Helper()
	state := runningApp(0)
	state.Since -= ran.Microseconds()
	if err := c.systemd().keepAppState(appPrefix+id, state); err != nil {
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

// hasImagesWithACheck gives a health check to every image that Podman downloads from now
// on.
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

// losesVolume makes the computer lose the volume with an ID, with its data.
func (c *computer) losesVolume(id string) {
	c.t.Helper()
	if err := os.Remove(filepath.Join(c.home, "volume-"+volumePrefix+id)); err != nil {
		c.t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(c.home, "volumes", volumePrefix+id)); err != nil {
		c.t.Fatal(err)
	}
}

// forgetsVolumes makes Podman begin with a new database, as if someone had put the damaged
// one away: it lists no volume, and the data of each one is still there. The test can put
// the database from before back.
func (c *computer) forgetsVolumes() (remembers func()) {
	c.t.Helper()
	before := map[string]string{}
	for _, name := range c.listedVolumes() {
		file := "volume-" + name
		content, err := os.ReadFile(filepath.Join(c.home, file))
		if err != nil {
			c.t.Fatal(err)
		}
		before[file] = string(content)
		if err := os.Remove(filepath.Join(c.home, file)); err != nil {
			c.t.Fatal(err)
		}
	}
	return func() {
		c.t.Helper()
		for file, content := range before {
			c.keepsFile(file, content)
		}
	}
}

// bringsBackVolume makes Podman list a volume with nothing that Nori said of it, as the
// unit of an app does when it starts with a new database.
func (c *computer) bringsBackVolume(id string) {
	c.t.Helper()
	name := volumePrefix + id
	c.keepsFile("volume-"+name, `{"Name":"`+name+`","Labels":{}}`+"\n")
}

// hasVolumeOfAnother makes Podman list a volume as one that someone else created with that
// name.
func (c *computer) hasVolumeOfAnother(name string) {
	c.t.Helper()
	c.keepsFile("volume-"+name, `{"Name":"`+name+`","Labels":{"owner":"someone"}}`+"\n")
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
	c.pullsWith(givesPrivateImages(registry, user, password))
}

// givesPrivateImages is the script of hasPrivateImages.
func givesPrivateImages(registry, user, password string) string {
	return `case "$5" in
"` + registry + `"/*)
	if [ "$(cat "$4")" != '` + authFile(registry, user, password) + `' ]; then
		echo 'Error: unable to copy from source: reading manifest 1 in site: unauthorized' >&2; exit 125
	fi ;;
*)
	if grep -q '"auth":' "$4"; then echo "Error: a credential was given for another registry" >&2; exit 125; fi ;;
esac
`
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
