package compose_test

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/compose"
)

// serviceWith returns a Compose file with the service web, whose only volume is this
// one, and what is at a path beside it.
func serviceWith(volume, path string, found compose.Found) compose.Source {
	return compose.Source{
		File:  fmt.Sprintf("services: {web: {image: nginx, volumes: [%q]}}", volume),
		Found: map[string]compose.Found{path: found},
	}
}

func TestVolumesOfTheFile(t *testing.T) {
	t.Parallel()
	const file = `
services:
  web: {image: nginx, volumes: ["data:/var/www:ro", {type: volume, source: Up.loads, target: /up}, /cache]}
  worker: {image: worker, volumes: ["data:/data"]}
volumes: {data: , Up.loads: {}, unused: {}}
`
	plan := planOf(t, source(file, nil), compose.Choices{})
	if got, want := fmt.Sprint(plan.Volumes), "[{data  [web worker]} {up-loads  [web]} {web-cache  [web]}]"; got != want {
		t.Errorf("the volumes are %s, want %s", got, want)
	}
	if got, want := fmt.Sprint(appOf(t, plan, "web").Document.Volumes), "[{data /var/www} {up-loads /up} {web-cache /cache}]"; got != want {
		t.Errorf("web has %s, want %s", got, want)
	}
	for _, text := range []string{"starts without the data", "an image can declare"} {
		if want := (finding{"", "volumes", text, ""}); !want.isIn(plan.Warnings) {
			t.Errorf("the warnings are %+v, want %q", plan.Warnings, text)
		}
	}
}

func TestVolumeThatTheAppCouldOnlyReadIsADifference(t *testing.T) {
	t.Parallel()
	const file = "{services: {web: {image: nginx, volumes: ['data:/data:ro', 'other:/other']}}, volumes: {data: , other: }}"
	plan := planOf(t, source(file, nil), compose.Choices{})
	if want := (finding{"web", "volumes", "can also write in the volume data", ""}); !want.isIn(plan.Differences) {
		t.Errorf("the differences are %+v, want %+v", plan.Differences, want)
	}
	if len(plan.Differences) != 1 {
		t.Errorf("the differences are %+v, want only the one of data", plan.Differences)
	}
}

func TestVolumeWithALongNameGetsAShorterOne(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a", 70)
	file := fmt.Sprintf("{services: {web: {image: nginx, volumes: ['%[1]sb:/b', '%[1]sc:/c']}}, volumes: {%[1]sb: , %[1]sc: }}", long)
	names := volumesOf(planOf(t, source(file, nil), compose.Choices{}))
	if len(names) != 2 {
		t.Fatalf("the volumes are %q, want two", names)
	}
	if names[0] == names[1] {
		t.Fatalf("both volumes have the name %q, want another one for each", names[0])
	}
	for _, name := range names {
		if len(name) > app.VolumeNameMaxLength {
			t.Errorf("a volume has the name %s, longer than Nori takes", name)
		}
	}
}

func TestVolumeWhereNoAppCanHaveOneStopsTheImport(t *testing.T) {
	t.Parallel()
	for folder, isFine := range map[string]bool{"/data/": true, "/my data": false, "/": false, "/100%": false} {
		t.Run(folder, func(t *testing.T) {
			t.Parallel()
			file := fmt.Sprintf("{services: {web: {image: nginx, volumes: ['/fine', 'data:%s']}}, volumes: {data: }}", folder)
			plan := convert(t, source(file, nil), compose.Choices{})
			want := finding{"web", "volumes", folder + ": it is not a folder where a volume can be", ""}
			if want.isIn(plan.Stops) == isFine {
				t.Errorf("the import is stopped by %+v, and whether the folder is fine is %t", plan.Stops, isFine)
			}
			if len(plan.Stops) > 1 {
				t.Errorf("the import is stopped by %+v, want one reason at most", plan.Stops)
			}
		})
	}
}

func TestTooManyVolumesOfAServiceStopTheImport(t *testing.T) {
	t.Parallel()
	var folders []string
	for i := range 101 {
		folders = append(folders, fmt.Sprintf("/data%d", i))
	}
	plan := convert(t, source(fmt.Sprintf("services: {web: {image: nginx, volumes: [%s]}}", strings.Join(folders, ", ")), nil), compose.Choices{})
	if want := (finding{"web", "volumes", "at most 100 volumes", ""}); !want.isIn(plan.Stops) {
		t.Errorf("the import is stopped by %+v, want %+v", plan.Stops, want)
	}
}

func TestVolumesOutsideTheFileAreNew(t *testing.T) {
	t.Parallel()
	const file = "{services: {web: {image: nginx, volumes: ['data:/data']}}, volumes: {data: {external: true}}}"
	plan := planOf(t, source(file, nil), compose.Choices{})
	if want := (finding{"", "volumes.data.external", "without its data", ""}); !want.isIn(plan.Differences) {
		t.Errorf("the differences are %+v, want %+v", plan.Differences, want)
	}
}

func TestFileBesideTheComposeFile(t *testing.T) {
	t.Parallel()
	plan := planOf(t, serviceWith("./nginx.conf:/etc/nginx/nginx.conf:ro", "nginx.conf",
		compose.Found{Kind: compose.FoundFile, Content: "server {}", Executable: true}), compose.Choices{})
	files := appOf(t, plan, "web").Document.Files
	if len(files) != 1 {
		t.Fatalf("the app has %d configuration files, want 1", len(files))
	}
	if got := files[0].Path.Value(); got != "/etc/nginx/nginx.conf" {
		t.Errorf("the file is at %s", got)
	}
	if got := files[0].Content; got != "server {}" {
		t.Errorf("the file has %q", got)
	}
	if !files[0].Executable.Value {
		t.Errorf("a program cannot run the file, and it could")
	}
	if len(plan.Volumes) != 0 {
		t.Errorf("the plan has the volumes %+v, want none", plan.Volumes)
	}
	if len(plan.Differences) != 0 {
		t.Errorf("the differences are %+v, want none", plan.Differences)
	}
}

func TestFileThatTheAppCouldChangeIsADifference(t *testing.T) {
	t.Parallel()
	plan := planOf(t, serviceWith("./a.conf:/a.conf", "a.conf", compose.Found{Kind: compose.FoundFile}), compose.Choices{})
	if want := (finding{"web", "volumes", "can only read ./a.conf", ""}); !want.isIn(plan.Differences) {
		t.Errorf("the differences are %+v, want %+v", plan.Differences, want)
	}
}

// volumesOf returns the names of the volumes of a plan.
func volumesOf(plan compose.Plan) []string {
	var names []string
	for _, volume := range plan.Volumes {
		names = append(names, volume.Name)
	}
	return names
}

func TestFolderWithoutAnythingBecomesAVolume(t *testing.T) {
	t.Parallel()
	for kind, text := range map[compose.FoundKind]string{
		compose.FoundNothing: "./data/db does not exist, so it becomes a volume, as a folder. " +
			"If the app needs a file or a folder of yours there, put it at that path, or correct the path in volumes of the Compose file",
		compose.FoundEmptyFolder: "./data/db is an empty folder, so it becomes a volume. " +
			"If the app needs files from it, put them there, or correct the path in volumes of the Compose file",
	} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			plan := planOf(t, serviceWith("./data/db:/data", "data/db", compose.Found{Kind: kind}), compose.Choices{})
			if got, want := volumesOf(plan), []string{"data-db"}; !slices.Equal(got, want) {
				t.Errorf("the volumes are %q, want %q", got, want)
			}
			want := []compose.Finding{{Service: "web", Key: "volumes", Text: text}} // without options, because none changes it
			if got := aboutService(plan.Warnings, "web"); !reflect.DeepEqual(got, want) {
				t.Errorf("the warnings about web are %+v, want %+v", got, want)
			}
			if choices := aboutKey(plan.Choices, "volumes"); len(choices) != 0 {
				t.Errorf("the plan also has the choices %+v, want none", choices)
			}
		})
	}
}

func TestFolderThatIsNotThereIsOneWarningForEachService(t *testing.T) {
	t.Parallel()
	file := source("{services: {web: {image: nginx, volumes: ['./none:/a', './none:/b']}, api: {image: api, volumes: ['./none:/a']}}}", nil)
	file.Found["none"] = compose.Found{Kind: compose.FoundNothing}
	plan := planOf(t, file, compose.Choices{})
	for _, service := range []string{"api", "web"} {
		if got := aboutService(plan.Warnings, service); len(got) != 1 {
			t.Errorf("the warnings about %s are %+v, want one", service, got)
		}
	}
}

func TestFolderWithSomethingInIt(t *testing.T) {
	t.Parallel()
	folder := func() compose.Source {
		made := serviceWith("./conf:/etc/app", "conf", compose.Found{Kind: compose.FoundFolder})
		made.Found["conf/a.conf"] = compose.Found{Kind: compose.FoundFile, Content: "a"}
		made.Found["conf/more/b.conf"] = compose.Found{Kind: compose.FoundFile, Content: "b"}
		made.Found["confusing"] = compose.Found{Kind: compose.FoundFile, Content: "c"}
		return made
	}
	as := func(use compose.FolderUse) compose.Choices {
		return compose.Choices{Folders: []compose.FolderChoice{{Path: "./conf/", Use: use}}}
	}
	t.Run("stops the import", func(t *testing.T) {
		t.Parallel()
		plan := convert(t, folder(), compose.Choices{})
		for _, option := range []string{"--folder conf=files", "--folder conf=volume"} {
			if want := (finding{"web", "volumes", "./conf is a folder", option}); !want.isIn(plan.Stops) {
				t.Errorf("the import is stopped by %+v, want %+v", plan.Stops, want)
			}
		}
	})
	t.Run("becomes files", func(t *testing.T) {
		t.Parallel()
		var paths []string
		for _, file := range appOf(t, planOf(t, folder(), as(compose.FolderAsFiles)), "web").Document.Files {
			paths = append(paths, file.Path.Value())
		}
		if want := []string{"/etc/app/a.conf", "/etc/app/more/b.conf"}; !slices.Equal(paths, want) {
			t.Errorf("the app has the files %q, want %q", paths, want)
		}
	})
	t.Run("becomes a volume", func(t *testing.T) {
		t.Parallel()
		plan := planOf(t, folder(), as(compose.FolderAsVolume))
		if got, want := volumesOf(plan), []string{"conf"}; !slices.Equal(got, want) {
			t.Errorf("the volumes are %q, want %q", got, want)
		}
		if want := (finding{"web", "volumes", "without what the folder has", "--folder conf=files"}); !want.isIn(plan.Choices) {
			t.Errorf("the choices are %+v, want %+v", plan.Choices, want)
		}
	})
}

func TestWhatCannotBeUsedBesideTheFileStopsTheImport(t *testing.T) {
	t.Parallel()
	for kind, text := range map[compose.FoundKind]string{
		compose.FoundOutside: "a link there leads outside", compose.FoundNotText: "not text", compose.FoundTooLarge: "at most 4 MiB, in 1000 files",
		compose.FoundUnreadable: "cannot be read", compose.FoundSpecial: "neither a file nor a folder",
	} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			plan := convert(t, serviceWith("./a:/a", "a", compose.Found{Kind: kind}), compose.Choices{})
			if want := (finding{"web", "volumes", text, ""}); !want.isIn(plan.Stops) {
				t.Errorf("the import is stopped by %+v, want %+v", plan.Stops, want)
			}
		})
	}
}

func TestLimitsOfConfigurationFiles(t *testing.T) {
	t.Parallel()
	const kib = 1 << 10
	for name, test := range map[string]struct {
		files, size int
		want        string // empty if the import goes on
	}{
		"the largest file":  {1, 256 * kib, ""},
		"a file too large":  {1, 256*kib + 1, "at most 256 KiB"},
		"as much as it can": {4, 256 * kib, ""},
		"too much together": {5, 256 * kib, "at most 1 MiB together"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var volumes []string
			files := map[string]string{}
			for i := range test.files {
				volumes = append(volumes, fmt.Sprintf("'./%d:/%d:ro'", i, i))
				files[fmt.Sprint(i)] = strings.Repeat("a", test.size)
			}
			plan := convert(t, source("services: {web: {image: nginx, volumes: ["+strings.Join(volumes, ", ")+"]}}", files), compose.Choices{})
			if test.want == "" && len(plan.Stops) != 0 {
				t.Errorf("this stops the import: %+v", plan.Stops)
			}
			if want := (finding{"web", "", test.want, ""}); test.want != "" && !want.isIn(plan.Stops) {
				t.Errorf("the import is stopped by %+v, want %+v", plan.Stops, want)
			}
		})
	}
}

func TestAVolumeThatIsNoMappingStopsTheImport(t *testing.T) {
	t.Parallel()
	plan := convert(t, source("{services: {web: {image: nginx, volumes: ['data:/data']}}, volumes: {data: local}}", nil), compose.Choices{})
	if want := (finding{"", "volumes.data", notValid, ""}); !want.isIn(plan.Stops) {
		t.Errorf("the import is stopped by %+v, want %+v", plan.Stops, want)
	}
}

func TestTwoThingsAtOnePathOfTheContainer(t *testing.T) {
	t.Parallel()
	t.Run("stop the import", func(t *testing.T) {
		t.Parallel()
		const file = "{services: {web: {image: nginx, volumes: ['data:/data'], tmpfs: /data/}}, volumes: {data: }}"
		plan := convert(t, source(file, nil), compose.Choices{})
		if want := (finding{"web", "volumes", "something of tmpfs", ""}); !want.isIn(plan.Stops) {
			t.Errorf("the import is stopped by %+v, want %+v", plan.Stops, want)
		}
	})
	t.Run("are the last one in the same list, as in Compose", func(t *testing.T) {
		t.Parallel()
		const file = "{services: {web: {image: nginx, volumes: ['one:/data', 'two:/data']}}, volumes: {one: , two: }}"
		plan := planOf(t, source(file, nil), compose.Choices{})
		if got := fmt.Sprint(appOf(t, plan, "web").Document.Volumes); got != "[{two /data}]" {
			t.Errorf("the app has %s, want only two", got)
		}
	})
}

func TestConfigsOfComposeAreConfigurationFiles(t *testing.T) {
	t.Parallel()
	const file = `
services: {web: {image: nginx, configs: [inline, {source: file, target: /etc/app.conf, mode: 0755}]}}
configs:
  inline: {content: "host=${HOST} $${KEPT}"}
  file: {file: ./app.conf}
`
	src := source(file, map[string]string{"app.conf": "a=${NOT_REPLACED}"})
	src.Found[".env"] = envFile("HOST=blog")
	files := appOf(t, planOf(t, src, compose.Choices{}), "web").Document.Files
	// The path, the content, where it comes from, and whether a program can run it.
	if got, want := fmt.Sprintf("%+v", files), `[{Path:/inline Content:host=blog ${KEPT} From: Executable:false} {Path:/etc/app.conf Content:a=${NOT_REPLACED} From:./app.conf Executable:true}]`; got != want {
		t.Errorf("the app has the files %s, want %s", got, want)
	}
}

func TestASecretInAConfigurationFileStopsTheImport(t *testing.T) {
	t.Parallel()
	const file = "{services: {web: {image: nginx, configs: [a]}}, configs: {a: {content: 'key=${API_KEY}'}}}"
	plan := convert(t, compose.Source{File: file, Found: env("API_KEY=x")}, compose.Choices{})
	if want := (finding{"web", "configs.a", "API_KEY", "--not-secret API_KEY"}); !want.isIn(plan.Stops) {
		t.Errorf("the import is stopped by %+v, want %+v", plan.Stops, want)
	}
}

func TestSecretsOfComposeAreFiles(t *testing.T) {
	t.Parallel()
	const file = `
services:
  db:
    image: postgres
    environment: {POSTGRES_PASSWORD_FILE: /run/secrets/db_password}
    secrets: [db_password, {source: other, target: /etc/key, uid: "70", mode: 0400}]
secrets:
  db_password: {file: ./password.txt}
  other: {environment: OTHER}
`
	src := source(file, map[string]string{"password.txt": "hunter2hunter2"})
	src.Found[".env"] = envFile("OTHER=value")
	plan := planOf(t, src, compose.Choices{NotSecrets: []string{"POSTGRES_PASSWORD_FILE"}})
	files := appOf(t, plan, "db").Document.SecretFiles
	if got, want := fmt.Sprint(files), "[{db_password /run/secrets/db_password   292} {other /etc/key 70  256}]"; got != want {
		t.Errorf("the app has %s, want %s", got, want)
	}
	if len(plan.Secrets) != 2 {
		t.Fatalf("the project has %d secrets, want 2", len(plan.Secrets))
	}
	for i, want := range []struct {
		name, value string
		from        compose.Origin
	}{{"db_password", "hunter2hunter2", compose.FromFile}, {"other", "value", compose.FromEnvFile}} {
		t.Run(want.name, func(t *testing.T) {
			t.Parallel()
			got := plan.Secrets[i]
			if got.Name != want.name {
				t.Errorf("secret %d is %q, want %q", i, got.Name, want.name)
			}
			if got.Value.Value() != want.value {
				t.Errorf("it has the value %q, want %q", got.Value.Value(), want.value)
			}
			if got.From != want.from {
				t.Errorf("it is from %s, want %s", got.From, want.from)
			}
		})
	}
}

// What Paths returns is all that a command collects, so nothing outside can be in it.
func TestPaths(t *testing.T) {
	t.Parallel()
	const file = `
services:
  web:
    image: nginx
    env_file: [.env, ./app.env, /etc/passwd, "https://example.com/a.env"]
    label_file: labels.txt
    volumes: ["./conf/../nginx.conf:/a", "${DATA}/db:/b", "../out:/c", "/etc:/d", "~/e:/e", "named:/f", "/anonymous"]
    configs: [a]
    secrets: [b]
  old: {image: nginx, volumes: ["./old:/old"]}
configs: {a: {file: ./a.txt}, unused: {file: ./unused.txt}}
secrets: {b: {file: b.txt}}
volumes: {named: }
`
	got := compose.Paths(compose.Source{File: file, Found: env("DATA=./data")}, compose.Choices{Without: []string{"old"}})
	want := []compose.Wanted{{Path: ".env"}, {Path: "a.txt"}, {Path: "app.env"}, {Path: "b.txt"}, {Path: "data/db"}, {Path: "nginx.conf"}}
	if !slices.Equal(got, want) {
		t.Errorf("the paths are %+v, want %+v", got, want)
	}
}

// A choice names a folder as the file has it, or as the plan shows it.
func TestPathsSayWhichFoldersBecomeFiles(t *testing.T) {
	t.Parallel()
	const file = "{services: {web: {image: nginx, volumes: ['./${DIR}:/a', './more:/b', '/etc:/c']}}}"
	for name, test := range map[string]struct {
		choices  []compose.FolderChoice
		hasFiles bool
	}{
		"nobody chose":             {nil, false},
		"a volume":                 {[]compose.FolderChoice{{Path: "conf", Use: compose.FolderAsVolume}}, false},
		"files":                    {[]compose.FolderChoice{{Path: "conf", Use: compose.FolderAsFiles}}, true},
		"files, by another path":   {[]compose.FolderChoice{{Path: "./a/../conf/", Use: compose.FolderAsFiles}}, true},
		"files, by the shown path": {[]compose.FolderChoice{{Path: "./${DIR}", Use: compose.FolderAsFiles}}, true},
		"a path of the machine":    {[]compose.FolderChoice{{Path: "/etc", Use: compose.FolderAsFiles}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := compose.Paths(compose.Source{File: file, Found: env("DIR=conf")}, compose.Choices{Folders: test.choices})
			if want := []compose.Wanted{{Path: ".env"}, {Path: "conf", HasFiles: test.hasFiles}, {Path: "more"}}; !slices.Equal(got, want) {
				t.Errorf("the paths are %+v, want %+v", got, want)
			}
		})
	}
}
