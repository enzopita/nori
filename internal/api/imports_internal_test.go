package api

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/compose-spec/compose-go/v2/types"

	"github.com/enzopita/nori/internal/compose"
	"github.com/enzopita/nori/internal/project"
)

// planWith returns the plan of a Compose file, as the API answers with it, if the .env
// gives a value to V.
func planWith(value string, source compose.Source, choices compose.Choices) ImportPlan {
	found := map[string]compose.Found{".env": {Kind: compose.FoundFile, Content: "V=" + value + "\n"}}
	for name, what := range source.Found {
		found[strings.ReplaceAll(name, "${V}", value)] = what
	}
	source.Found = found
	return importPlanOf(project.ImportPlan{Plan: compose.Convert(source, choices, compose.Machine{Architecture: "amd64"})})
}

func shownWith(t *testing.T, value string, source compose.Source, choices compose.Choices) string {
	t.Helper()
	shown, err := json.MarshalIndent(planWith(value, source, choices), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return string(shown)
}

// checkShowsNothing fails if the plan of a Compose file is not the same with two values
// of V: whoever reads it could then tell which one the .env has.
func checkShowsNothing(t *testing.T, source compose.Source, choices compose.Choices, one, other string) {
	t.Helper()
	if first, second := shownWith(t, one, source, choices), shownWith(t, other, source, choices); first != second {
		t.Errorf("the plan tells %q from %q:\n%s", one, other, firstDifference(first, second))
	}
}

func firstDifference(one, other string) string {
	lines, others := strings.Split(one, "\n"), strings.Split(other, "\n")
	for i := range min(len(lines), len(others)) {
		if lines[i] != others[i] {
			return lines[i] + "\n" + others[i]
		}
	}
	return "one of them has more lines"
}

func TestPlanIsTheSameWithAnyTextOfTheEnv(t *testing.T) {
	t.Parallel()
	const numbers, words, flags = "11 22", "quiet otter", "true false"
	file := compose.Found{Kind: compose.FoundFile, Content: "A=b"}
	folder := map[string]compose.Found{"conf": {Kind: compose.FoundFolder}, "conf/a": file}
	fromEnv := func(kind compose.FoundKind) map[string]compose.Found {
		return map[string]compose.Found{"${V}": {Kind: kind, Content: "A=b"}, "${V}/a": file}
	}
	as := func(path string, use compose.FolderUse) compose.Choices {
		return compose.Choices{Folders: []compose.FolderChoice{{Path: path, Use: use}}}
	}
	for name, test := range map[string]struct {
		service string // what it has besides its image
		rest    string // of the file
		values  string // the two of V
		found   map[string]compose.Found
		choices compose.Choices
	}{
		"an image":                               {rest: ", db: {image: '${V}'}", values: words},
		"a variable":                             {service: "environment: {A: 'a ${V}'}", values: words},
		"a variable in a list":                   {service: "environment: ['A=${V}']", values: words},
		"a command":                              {service: "command: 'serve --name=${V}'", values: words},
		"a command in a list":                    {service: "command: [serve, '${V}']", values: words},
		"an entrypoint":                          {service: "entrypoint: ['/${V}']", values: words},
		"a character that no command can have":   {service: "command: ['a${V}']", values: "\ufdd0 \ufdd1"},
		"a file of variables":                    {service: "env_file: './${V}'", values: words, found: fromEnv(compose.FoundFile)},
		"a file of variables that is not there":  {service: "env_file: './${V}'", values: words, found: fromEnv(compose.FoundNothing)},
		"a test":                                 {service: "healthcheck: {test: 'ping ${V}'}", values: words},
		"a service to wait for":                  {service: "depends_on: ['${V}']", values: words},
		"a service to wait for that is there":    {service: "depends_on: ['${V}']", rest: ", quiet: {image: a}, otter: {image: b}", values: words},
		"what to wait for":                       {service: "depends_on: {db: {condition: '${V}'}}", rest: ", db: {image: a, healthcheck: {test: ping}}", values: "service_started service_healthy"},
		"a service that restarts others":         {service: "depends_on: {db: {condition: service_started, restart: '${V}'}}", rest: ", db: {image: a}", values: flags},
		"a port that someone chose another for":  {service: "ports: ['${V}:80', '9000:81', '9001:81']", values: "4242 4343", choices: compose.Choices{Ports: []compose.PortChoice{{Service: "web", Machine: 9100, Container: 80}, {Service: "web", Machine: 9100, Container: 81}}}},
		"a volume without a name":                {service: "volumes: ['/opt/${V}']", values: words},
		"a volume with a name":                   {service: "volumes: ['data:/opt/${V}']", rest: "}, volumes: {data: {}", values: words},
		"the name of a volume":                   {service: "volumes: ['${V}:/data']", rest: "}, volumes: {quiet: {}, otter: {}", values: words},
		"the name of a volume, and its folder":   {service: "volumes: ['${V}:/${V}']", rest: "}, volumes: {quiet: {}, otter: {}", values: words},
		"the name of a volume with options":      {service: "volumes: ['${V}:/data']", rest: "}, volumes: {quiet: {driver: nfs, external: true}, otter: {driver: nfs, external: true}", values: words},
		"the name of a volume that is not there": {service: "volumes: ['${V}:/data']", values: words},
		"a folder that is not there":             {service: "volumes: ['./${V}:/data']", values: words, found: fromEnv(compose.FoundNothing)},
		"a folder that is not there, in another": {service: "volumes: ['./${V}:/${V}']", values: words, found: fromEnv(compose.FoundNothing)},
		"a folder that is empty":                 {service: "volumes: ['./${V}:/data']", values: words, found: fromEnv(compose.FoundEmptyFolder)},
		"a folder":                               {service: "volumes: ['./${V}:/data']", values: words, found: fromEnv(compose.FoundFolder)},
		"a folder that becomes a volume":         {service: "volumes: ['./${V}:/data']", values: words, found: fromEnv(compose.FoundFolder), choices: as("${V}", compose.FolderAsVolume)},
		"a folder that becomes files":            {service: "volumes: ['./${V}:/data']", values: words, found: fromEnv(compose.FoundFolder), choices: as("${V}", compose.FolderAsFiles)},
		"where the files of a folder go":         {service: "volumes: ['./conf:/opt/${V}']", values: words, found: folder, choices: as("conf", compose.FolderAsFiles)},
		"where the volume of a folder goes":      {service: "volumes: ['./conf:/opt/${V}']", values: words, found: folder, choices: as("conf", compose.FolderAsVolume)},
		"a file":                                 {service: "volumes: ['./${V}:/data']", values: words, found: fromEnv(compose.FoundFile)},
		"where a file goes":                      {service: "volumes: ['./conf/a:/opt/${V}']", values: words, found: folder},
		"a path of the machine":                  {service: "volumes: ['/${V}:/data']", values: words},
		"two mounts in one place":                {service: "volumes: ['a:/${V}'], tmpfs: '/${V}'", rest: "}, volumes: {a: {}", values: words},
		"a folder in memory":                     {service: "volumes: [{type: tmpfs, target: '/${V}', tmpfs: {mode: 0700}}]", values: numbers},
		"a folder of tmpfs":                      {service: "tmpfs: '/${V}:mode=7${V}'", values: numbers},
		"a config":                               {service: "configs: ['${V}']", rest: "}, configs: {quiet: {content: a}, otter: {content: a}", values: words},
		"a config that is not there":             {service: "configs: ['${V}']", values: words},
		"a config with another owner":            {service: "configs: [{source: '${V}', uid: '5'}]", rest: "}, configs: {quiet: {content: a}, otter: {content: a}", values: words},
		"where a config goes":                    {service: "configs: [{source: a, target: '/${V}'}]", rest: "}, configs: {a: {content: a}", values: words},
		"what a config has":                      {service: "configs: [{source: a, target: /a}]", rest: "}, configs: {a: {content: '${V}'}", values: words},
		"the file of a config":                   {service: "configs: [{source: a, target: /a}]", rest: "}, configs: {a: {file: './${V}'}", values: words, found: fromEnv(compose.FoundFile)},
		"the file of a config that is not there": {service: "configs: [{source: a, target: /a}]", rest: "}, configs: {a: {file: './${V}'}", values: words, found: fromEnv(compose.FoundNothing)},
		"a secret":                               {service: "secrets: ['${V}']", rest: "}, secrets: {quiet: {content: a}, otter: {content: a}", values: words},
		"a secret that is not there":             {service: "secrets: ['${V}']", values: words},
		"where a secret goes":                    {service: "secrets: [{source: a, target: '/${V}'}]", rest: "}, secrets: {a: {content: a}", values: numbers},
		"what a secret has":                      {service: "secrets: [a]", rest: "}, secrets: {a: {environment: V}", values: words},
		"a user":                                 {service: "user: '${V}'", values: words},
		"a folder to work in":                    {service: "working_dir: '/${V}/'", values: words},
		"a signal":                               {service: "stop_signal: '${V}'", values: "SIGINT SIGHUP"},
		"no limit of memory, and one of deploy":  {service: "mem_limit: '${V}m', deploy: {resources: {limits: {memory: 22m}}}", values: "0 22"},
		"one of memory, and none of deploy":      {service: "mem_limit: 22m, deploy: {resources: {limits: {memory: '${V}m'}}}", values: "0 22"},
		"copies":                                 {service: "deploy: {replicas: '${V}'}", values: numbers},
		"the address of a host":                  {service: "extra_hosts: ['db:1.1.1.${V}']", values: numbers},
		"the name of a host":                     {service: "extra_hosts: ['${V}:1.1.1.1']", values: words},
		"a capability that an app loses":         {service: "cap_drop: ['${V}']", values: "CHOWN KILL"},
		"a capability that an app gets":          {service: "cap_add: ['${V}']", values: "NET_ADMIN SYS_TIME"},
		"a setting of security":                  {service: "security_opt: ['${V}']", values: words},
		"a way to restart":                       {service: "restart: '${V}'", values: "always unless-stopped"},
		"a network":                              {service: "network_mode: '${V}'", values: "bridge default"},
		"another name in a network":              {service: "networks: {a: {aliases: ['${V}']}}", values: words},
		"a policy":                               {service: "pull_policy: '${V}'", values: "always missing"},
		"a platform":                             {service: "platform: '${V}'", values: "linux/amd64 linux/x86_64"},
		"another platform":                       {service: "platform: '${V}'", values: "linux/s390x windows/amd64"},
		"a check of a job that is turned off":    {service: "restart: 'no', healthcheck: {disable: '${V}'}", values: flags},
		"a test of one word that is off":         {service: "healthcheck: {test: ['${V}'], disable: true}", values: "NONE CMD"},
		"the mode of a folder in memory":         {service: "volumes: [{type: tmpfs, target: /run, tmpfs: {mode: '${V}'}}]", values: "0 0700"},
		"a capability that every app has":        {service: "cap_add: ['${V}']", values: "CHOWN NET_ADMIN"},
		"a capability besides another":           {service: "cap_add: [SYS_TIME, '${V}']", values: "CHOWN NET_ADMIN"},
		"a secret in a command":                  {service: "command: 'serve ${V}'", values: "quiet qu;et", choices: compose.Choices{Secrets: []string{"V"}}},
		"the name of the project":                {rest: "}, name: '${V}', x-a: {", values: words},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			image := "image: nginx"
			if test.service != "" {
				image += ", "
			}
			source := compose.Source{File: "{services: {web: {" + image + test.service + "}" + test.rest + "}}", Folder: "blog", Found: test.found}
			one, other, _ := strings.Cut(test.values, " ")
			if plan := planWith(one, source, test.choices); len(plan.Apps) == 0 {
				t.Fatalf("the plan has no app, so it shows nothing: %+v", plan.Stops)
			}
			checkShowsNothing(t, source, test.choices, one, other)
		})
	}
}

// decides are the keys whose value decides whether the import is possible, which the plan
// has to say.
var decides = []string{"privileged", "scale"}

// numbers are the keys that take numbers, times, switches and ports, which the plan shows
// as they are. It shows no text that the .env gives to them.
var numbers = []string{"cpus", "init", "mem_limit", "pids_limit", "ports", "read_only", "shm_size", "stop_grace_period", "ulimits"}

// This is also about the keys that Nori will know one day.
func TestNoKeyOfAServiceShowsATextOfTheEnv(t *testing.T) {
	t.Parallel()
	for _, field := range reflect.VisibleFields(reflect.TypeFor[types.ServiceConfig]()) {
		key, _, _ := strings.Cut(field.Tag.Get("yaml"), ",")
		if key == "" || key == "-" || slices.Contains(decides, key) {
			continue
		}
		tried := [][2]string{{"quiet", "otter"}, {"/quiet", "/otter"}}
		if !slices.Contains(numbers, key) {
			tried = append(tried, [2]string{"11", "22"}, [2]string{"true", "false"}, [2]string{"11m", "22m"})
		}
		t.Run(key, func(t *testing.T) {
			t.Parallel()
			for _, value := range []string{"'${V}'", "['${V}']", "{a: '${V}'}"} {
				for _, values := range tried {
					source := compose.Source{File: fmt.Sprintf("services: {web: {image: nginx, %s: %s}}", key, value), Folder: "blog"}
					checkShowsNothing(t, source, compose.Choices{}, values[0], values[1])
				}
			}
		})
	}
}
