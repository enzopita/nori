package compose_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/enzopita/nori/internal/compose"
)

// secretsOf returns the names of the secrets of a plan.
func secretsOf(plan compose.Plan) []string {
	var names []string
	for _, secret := range plan.Secrets {
		names = append(names, secret.Name)
	}
	return names
}

func TestVariablesThatLookLikeASecretBecomeOne(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]bool{
		"POSTGRES_PASSWORD": true, "MYSQL_ROOT_PASSWD": true, "APP_SECRET": true, "ApiToken": true, "encryption_key": true,
		"AWS_CREDENTIALS": true, "POSTGRES_USER": false, "PASS": false, "TZ": false,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plan := planOf(t, source("services: {db: {image: postgres, environment: {"+name+": written-here}}}", nil), compose.Choices{})
			if got := slices.Contains(secretsOf(plan), name); got != want {
				t.Errorf("it is a secret: %t, want %t", got, want)
			}
			shown := "written-here"
			if want {
				shown = "${" + name + "}"
			}
			if got := variable(t, plan, "db", name).Shown(); got != shown {
				t.Errorf("the plan shows %q, want %q", got, shown)
			}
			if got := variable(t, plan, "db", name).Value(); got != "written-here" {
				t.Errorf("the app gets %q, want written-here", got)
			}
		})
	}
}

func TestOptionsCorrectWhatIsASecret(t *testing.T) {
	t.Parallel()
	const file = "services: {web: {image: nginx, environment: {MONKEY_NAME: george, PIN: '1234'}}}"
	plan := planOf(t, source(file, nil), compose.Choices{Secrets: []string{"PIN"}, NotSecrets: []string{"MONKEY_NAME"}})
	if got := secretsOf(plan); !slices.Equal(got, []string{"PIN"}) {
		t.Errorf("the secrets are %q, want only PIN", got)
	}
}

func TestEverySecretNamesTheOptionThatCorrectsIt(t *testing.T) {
	t.Parallel()
	const file = "services: {web: {image: nginx, environment: {MONKEY_NAME: george}}}"
	plan := planOf(t, source(file, nil), compose.Choices{})
	if want := (finding{"", "secrets", "MONKEY_NAME", "--not-secret MONKEY_NAME"}); !want.isIn(plan.Choices) {
		t.Errorf("the choices are %+v, want %+v", plan.Choices, want)
	}
}

// The template of Umami, and many others, give the password of the database to the app
// in an address.
func TestOnePasswordInTwoServicesIsOneSecret(t *testing.T) {
	t.Parallel()
	const file = `
services:
  umami:
    image: umami
    environment: {DATABASE_URL: "postgresql://umami:${DB_PASS}@db:5432/umami"}
  db:
    image: postgres
    environment: {POSTGRES_PASSWORD: "${DB_PASS}"}
`
	plan := planOf(t, compose.Source{File: file, Found: env("DB_PASS=hunter2hunter2")}, compose.Choices{})
	if got := secretsOf(plan); !slices.Equal(got, []string{"DB_PASS"}) {
		t.Fatalf("the secrets are %q, want only DB_PASS", got)
	}
	if got := plan.Secrets[0].Apps; !slices.Equal(got, []string{"db", "umami"}) {
		t.Errorf("the secret is of %q, want db and umami", got)
	}
	if got := plan.Secrets[0].From; got != compose.FromEnvFile {
		t.Errorf("the secret is from %s, want %s", got, compose.FromEnvFile)
	}
	for app, want := range map[string][2]string{
		"umami": {"DATABASE_URL", "postgresql://umami:${DB_PASS}@db:5432/umami"},
		"db":    {"POSTGRES_PASSWORD", "${DB_PASS}"},
	} {
		t.Run(app, func(t *testing.T) {
			t.Parallel()
			if got := variable(t, plan, app, want[0]).Document(); got != want[1] {
				t.Errorf("its document has %q, want %q", got, want[1])
			}
		})
	}
	if got := variable(t, plan, "umami", "DATABASE_URL").Value(); got != "postgresql://umami:hunter2hunter2@db:5432/umami" {
		t.Errorf("the app gets %q", got)
	}
}

func TestSecretsWithTheSameNameAndOtherValues(t *testing.T) {
	t.Parallel()
	const file = `
services:
  blog: {image: blog, environment: {PASSWORD: one}}
  shop: {image: shop, environment: {PASSWORD: two}}
`
	plan := planOf(t, source(file, nil), compose.Choices{})
	if got := secretsOf(plan); !slices.Equal(got, []string{"PASSWORD", "SHOP_PASSWORD"}) {
		t.Errorf("the secrets are %q, want PASSWORD and SHOP_PASSWORD", got)
	}
	if got := variable(t, plan, "shop", "PASSWORD").Document(); got != "${SHOP_PASSWORD}" {
		t.Errorf("the document has %q, want the other secret", got)
	}
}

func TestTheNameOfASecretIsOneThatADocumentCanWrite(t *testing.T) {
	t.Parallel()
	plan := planOf(t, source("services: {web: {image: x, environment: {xpack.api-key: abc}}}", nil), compose.Choices{})
	if got := secretsOf(plan); !slices.Equal(got, []string{"xpack_api_key"}) {
		t.Errorf("the secrets are %q, want xpack_api_key", got)
	}
}

func TestTheNameOfASecretFitsInADocument(t *testing.T) {
	t.Parallel()
	name := strings.Repeat("A", 251) + "_KEY" // as long as the name of a variable can be
	file := "services: {web: {image: x, environment: {" + name + ": one}}, api: {image: x, environment: {" + name + ": two}}}"
	plan := planOf(t, source(file, nil), compose.Choices{})
	names := secretsOf(plan)
	if len(names) != 2 {
		t.Fatalf("the secrets are %q, want two", names)
	}
	if names[0] == names[1] {
		t.Fatalf("both secrets have the name %q, want another one for each", names[0])
	}
	for _, secret := range names {
		if len(secret) > 255 {
			t.Errorf("a secret has a name of %d characters, want at most 255", len(secret))
		}
	}
}

func TestAnEmptyValueIsNoSecret(t *testing.T) {
	t.Parallel()
	plan := planOf(t, compose.Source{File: "services: {web: {image: x, environment: {A_KEY: '', B_KEY: '${B}'}}}", Found: env("B=")}, compose.Choices{})
	if len(plan.Secrets) != 0 {
		t.Errorf("the secrets are %q, want none", secretsOf(plan))
	}
}

func TestWhatComposeEscapesStaysText(t *testing.T) {
	t.Parallel()
	const file = `
services:
  db:
    image: postgres
    environment: {POSTGRES_PASSWORD: hunter2hunter2, SCRIPT: "echo $${POSTGRES_PASSWORD} $$HOME"}
    command: ["sh", "-c", "psql -p $${POSTGRES_PASSWORD}"]
    healthcheck: {test: "pg_isready -U $${POSTGRES_USER}"}
`
	plan := planOf(t, source(file, nil), compose.Choices{})
	document := appOf(t, plan, "db").Document
	for name, test := range map[string]struct {
		text            compose.Text
		value, document string
	}{
		"a variable":     {variable(t, plan, "db", "SCRIPT"), "echo ${POSTGRES_PASSWORD} $HOME", "echo $${POSTGRES_PASSWORD} $HOME"},
		"a command":      {document.Command[2], "psql -p ${POSTGRES_PASSWORD}", "psql -p $${POSTGRES_PASSWORD}"},
		"a health check": {document.HealthCheck.Test[1], "pg_isready -U ${POSTGRES_USER}", "pg_isready -U $${POSTGRES_USER}"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := test.text.Value(); got != test.value {
				t.Errorf("the app gets %q, want %q", got, test.value)
			}
			if got := test.text.Document(); got != test.document {
				t.Errorf("the document has %q, want %q", got, test.document)
			}
			if got := test.text.Secrets(); len(got) != 0 {
				t.Errorf("it has the secrets %q, want none", got)
			}
		})
	}
	if len(plan.Missing) != 0 {
		t.Errorf("the plan asks for %+v", plan.Missing)
	}
}

// A document writes ${ as $${, wherever the two characters come from.
func TestTheDocumentEscapesWhatTwoPartsMake(t *testing.T) {
	t.Parallel()
	plan := planOf(t, compose.Source{File: "services: {web: {image: x, environment: {A: '$$${B}'}}}", Found: env("B={PASSWORD}")}, compose.Choices{})
	if got := variable(t, plan, "web", "A").Document(); got != "$${PASSWORD}" {
		t.Errorf("the document has %q, want $${PASSWORD}", got)
	}
}

// missingOf returns the names of the variables that have no value.
func missingOf(plan compose.Plan) []string {
	var names []string
	for _, missing := range plan.Missing {
		names = append(names, missing.Name)
	}
	return names
}

func TestASecretAfterADollar(t *testing.T) {
	t.Parallel()
	t.Run("is part of a larger secret in a variable", func(t *testing.T) {
		t.Parallel()
		plan := planOf(t, compose.Source{File: "services: {web: {image: x, environment: {A: '$$${PASSWORD}'}}}", Found: env("PASSWORD=x")}, compose.Choices{})
		got := variable(t, plan, "web", "A")
		if want := "${A}"; got.Document() != want {
			t.Errorf("the document has %q, want %q", got.Document(), want)
		}
		if want := "$x"; got.Value() != want {
			t.Errorf("the app gets %q, want %q", got.Value(), want)
		}
	})
	t.Run("stops the import in a command", func(t *testing.T) {
		t.Parallel()
		plan := convert(t, compose.Source{File: "services: {web: {image: x, command: ['$$${PASSWORD}']}}", Found: env("PASSWORD=x")}, compose.Choices{})
		if want := (finding{"web", "command", "right before a secret", ""}); !want.isIn(plan.Stops) {
			t.Errorf("the import is stopped by %+v, want %+v", plan.Stops, want)
		}
	})
}

func TestSecretsThatEveryUserOfTheMachineCanReadAreWarnings(t *testing.T) {
	t.Parallel()
	for key, service := range map[string]string{
		"command":          "command: 'redis-server --requirepass ${REDIS_PASSWORD}'",
		"entrypoint":       "entrypoint: ['redis-server', '--requirepass=${REDIS_PASSWORD}']",
		"healthcheck.test": "healthcheck: {test: [CMD, redis-cli, -a, '${REDIS_PASSWORD}', ping]}",
	} {
		t.Run(key, func(t *testing.T) {
			t.Parallel()
			plan := planOf(t, compose.Source{File: "services: {redis: {image: redis, " + service + "}}", Found: env("REDIS_PASSWORD=x")}, compose.Choices{})
			if want := (finding{"redis", key, "REDIS_PASSWORD", ""}); !want.isIn(plan.Warnings) {
				t.Errorf("the warnings are %+v, want %+v", plan.Warnings, want)
			}
		})
	}
}

func TestASecretWhereNoriTakesNoneStopsTheImport(t *testing.T) {
	t.Parallel()
	for key, service := range map[string]string{
		"image":       "image: 'nginx:${KEY}'",
		"user":        "image: nginx, user: '${KEY}'",
		"mem_limit":   "image: nginx, mem_limit: '${KEY}'",
		"volumes":     "image: nginx, volumes: ['./${KEY}:/data']",
		"ports":       "image: nginx, ports: ['${KEY}:80']",
		"working_dir": "image: nginx, working_dir: '/${KEY}'",
		"env_file":    "image: nginx, env_file: '${KEY}'",
		"entrypoint":  "image: nginx, entrypoint: ['/${KEY}', run]",
		"command":     "image: nginx, entrypoint: [], command: ['${KEY}', run]",
	} {
		t.Run(key, func(t *testing.T) {
			t.Parallel()
			plan := convert(t, compose.Source{File: "services: {web: {" + service + "}}", Found: env("KEY=1")}, compose.Choices{})
			if want := (finding{"web", key, "accepts no secret here", "--not-secret KEY"}); !want.isIn(plan.Stops) {
				t.Errorf("the import is stopped by %+v, want %+v", plan.Stops, want)
			}
		})
	}
}

func TestOnlyTheNameOfTheProgramCannotHaveASecret(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		service string
		stops   string // the key that stops the import, or empty
		warns   string // the key with a warning, or empty
	}{
		"in a part of the entrypoint":                {"entrypoint: '/opt/${KEY}/run serve'", "entrypoint", ""},
		"in the entrypoint of a job":                 {"restart: 'no', entrypoint: ['/opt/${KEY}/run']", "entrypoint", ""},
		"in a part of the command, which is all":     {"entrypoint: '', command: '/opt/${KEY}/run serve'", "command", ""},
		"in an argument of the entrypoint":           {"entrypoint: ['/opt/run', '${KEY}']", "", "entrypoint"},
		"in the command, after an entrypoint":        {"entrypoint: ['/opt/run'], command: ['${KEY}']", "", "command"},
		"in the command, after a program":            {"entrypoint: [], command: ['/opt/run', '${KEY}']", "", "command"},
		"in the command, which only the image knows": {"command: ['${KEY}', serve]", "", "command"},
		"in the program of a health check":           {"healthcheck: {test: [CMD, '/opt/${KEY}/check', x]}", "healthcheck.test", ""},
		"in an argument of a health check":           {"healthcheck: {test: [CMD, /opt/check, '${KEY}']}", "", "healthcheck.test"},
		"in the text of a health check":              {"healthcheck: {test: '${KEY} check'}", "", "healthcheck.test"},
		"nowhere, because it is escaped":             {"entrypoint: ['/opt/$${KEY}/run']", "", ""},
		"nowhere, because the command has it so":     {"entrypoint: [], command: ['/opt/$${KEY}/run']", "", ""},
		"nowhere, because the check has it so":       {"healthcheck: {test: [CMD, '/opt/$${KEY}/check']}", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plan := convert(t, compose.Source{File: "services: {web: {image: nginx, " + test.service + "}}", Found: env("KEY=1")}, compose.Choices{})
			var stops, warns []string
			for _, stop := range plan.Stops {
				stops = append(stops, stop.Key)
			}
			for _, warning := range plan.Warnings {
				if strings.Contains(warning.Text, "every user of the machine") {
					warns = append(warns, warning.Key)
				}
			}
			if got := strings.Join(stops, " "); got != test.stops {
				t.Errorf("the import is stopped by %q, want %q: %+v", got, test.stops, plan.Stops)
			}
			if stop := (finding{"web", test.stops, "and KEY is one. Its arguments can have one", "--not-secret KEY"}); test.stops != "" && !stop.isIn(plan.Stops) {
				t.Errorf("the import is stopped by %+v, want %+v", plan.Stops, stop)
			}
			if got := strings.Join(warns, " "); test.stops == "" && got != test.warns {
				t.Errorf("the plan warns of %q, want %q: %+v", got, test.warns, plan.Warnings)
			}
		})
	}
}

func TestThePlanNeverShowsAValue(t *testing.T) {
	t.Parallel()
	const value = "hunter2hunter2"
	for name, test := range map[string]struct {
		source  compose.Source
		choices compose.Choices
	}{
		"of the .env": {source: compose.Source{File: "services: {web: {image: x, environment: {A: 'a ${B} c'}}}", Found: env("B=" + value)}},
		"of a secret": {source: compose.Source{File: "services: {web: {image: x, environment: {PASSWORD: " + value + "}}}"}},
		"of a secret in another service": {source: compose.Source{File: `
services:
  db: {image: postgres, environment: {POSTGRES_PASSWORD: ` + value + `}}
  web: {image: web, environment: {DATABASE_URL: "postgres://user:` + value + `@db"}}`}},
		"of a secret in a command": {source: compose.Source{File: "services: {db: {image: redis, environment: {PASSWORD: " + value + "}, command: 'redis --requirepass=" + value + "'}}"}},
		"of a secret in a label":   {source: compose.Source{File: "services: {db: {image: redis, environment: {PASSWORD: " + value + "}, networks: {a: {aliases: [" + value + "]}}}}"}},
		"in an address":            {source: compose.Source{File: "services: {web: {image: web, environment: {DATABASE_URL: 'postgres://user:" + value + "@db'}}}"}},
		"of a default":             {source: compose.Source{File: "services: {web: {image: web, environment: {A: '${PASSWORD:-" + value + "}'}}}"}},
		"that a person gave": {source: compose.Source{
			File: "services: {web: {image: 'x:${TAG}'}}", Values: map[string]compose.Answer{"TAG": {Value: value}},
		}},
		"of a file of variables": {source: source("services: {web: {image: x, env_file: app.env}}", map[string]string{"app.env": "A=" + value})},
		"of a file":              {source: source("services: {web: {image: x, volumes: ['./a.conf:/a.conf']}}", map[string]string{"a.conf": value})},
		"in the name of a volume": {source: compose.Source{
			File: "services: {web: {image: x, volumes: ['./${D}/db:/data']}}", Found: envAnd("D="+value, value+"/db", compose.FoundNothing),
		}},
		"in the option for a folder": {source: compose.Source{
			File: "services: {web: {image: x, volumes: ['./${D}/db:/data']}}", Found: envAnd("D="+value, value+"/db", compose.FoundFolder),
		}},
		"of an option in memory":  {source: compose.Source{File: "services: {web: {image: x, tmpfs: '/tmp:uid=${A}'}}", Found: env("A=" + value)}},
		"of a capability":         {source: compose.Source{File: "services: {web: {image: x, cap_drop: ['${A}']}}", Found: env("A=" + value)}},
		"of the owner of a file":  {source: compose.Source{File: "{services: {web: {image: x, secrets: [{source: s, uid: '${A}'}]}}, secrets: {s: {environment: B}}}", Found: env("B=b\nA=" + value)}},
		"of the host of an extra": {source: compose.Source{File: "services: {web: {image: x, extra_hosts: ['a:${A}']}}", Found: env("A=" + value)}},
		"that is not a secret": {
			source:  compose.Source{File: "services: {web: {image: web, environment: {PASSWORD: '${PASSWORD}'}}}", Found: env("PASSWORD=" + value)},
			choices: compose.Choices{NotSecrets: []string{"PASSWORD"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plan := convert(t, test.source, test.choices)
			for i := range plan.Apps {
				for j := range plan.Apps[i].Document.Files {
					plan.Apps[i].Document.Files[j].Content = "" // the one thing that is not a Text
				}
			}
			if shown := fmt.Sprintf("%+v %#v", plan, plan.Secrets); strings.Contains(shown, value) {
				t.Errorf("the plan shows the value: %s", shown)
			}
		})
	}
}

func TestMissingValues(t *testing.T) {
	t.Parallel()
	const file = `
services:
  web:
    image: "nginx:${TAG}"
    environment: {A: "${ONE}", PASSWORD: "${DB_PASS}", B: "${WITH_DEFAULT:-x}", C: "${NEEDED:?tell me}", D: }
  db: {image: postgres, command: "run ${ONE}", ports: ["${PORT}:80"]}
`
	plan := convert(t, source(file, nil), compose.Choices{})
	want := []compose.Missing{
		{Name: "D", Services: []string{"web"}},
		{Name: "DB_PASS", Secret: true, Services: []string{"web"}},
		{Name: "NEEDED", Services: []string{"web"}},
		{Name: "ONE", Services: []string{"db", "web"}},
		{Name: "PORT", Services: []string{"db"}},
		{Name: "TAG", Services: []string{"web"}},
	}
	if got := fmt.Sprint(plan.Missing); got != fmt.Sprint(want) {
		t.Errorf("these have no value: %s, want %v", got, want)
	}
	if len(plan.Stops) != 0 {
		t.Errorf("this also stops the import: %+v", plan.Stops)
	}
}

func TestMissingValuesOfEnvFiles(t *testing.T) {
	t.Parallel()
	for name, source := range map[string]compose.Source{
		"the .env":    {File: "services: {web: {image: x, environment: {A: '${A}'}}}", Found: env("A=http://${DOMAIN}/")},
		"an env_file": source("services: {web: {image: x, env_file: app.env}}", map[string]string{"app.env": "A=http://${DOMAIN}/"}),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plan := convert(t, source, compose.Choices{})
			if got, want := missingOf(plan), []string{"DOMAIN"}; !slices.Equal(got, want) {
				t.Errorf("these have no value: %q, want %q", got, want)
			}
			source.Values = map[string]compose.Answer{"DOMAIN": {Value: "blog.example"}}
			if got := variable(t, planOf(t, source, compose.Choices{}), "web", "A").Value(); got != "http://blog.example/" {
				t.Errorf("the app gets %q", got)
			}
		})
	}
}

func TestAnswersGiveValues(t *testing.T) {
	t.Parallel()
	const file = "services: {db: {image: postgres, environment: {POSTGRES_PASSWORD: '${DB_PASSWORD}', NAME: '${NAME}'}}}"
	plan := planOf(t, compose.Source{File: file, Values: map[string]compose.Answer{
		"DB_PASSWORD": {Value: "abc", Generated: true}, "NAME": {Value: "blog"},
	}}, compose.Choices{})
	if got := variable(t, plan, "db", "NAME").Value(); got != "blog" {
		t.Errorf("the app gets %q, want blog", got)
	}
	if got := plan.Secrets[0].From; got != compose.FromNori {
		t.Errorf("the secret is from %s, want %s", got, compose.FromNori)
	}
}

func TestTheEnvironmentOfTheProcessIsNotUsed(t *testing.T) {
	t.Setenv("NORI_TEST_LEAK", "leaked")
	const file = `
services:
  web:
    image: nginx
    user: "${NORI_TEST_LEAK}"
    environment: {A: "${NORI_TEST_LEAK}", NORI_TEST_LEAK: }
    env_file: app.env
`
	plan := convert(t, source(file, map[string]string{"app.env": "B=${NORI_TEST_LEAK}"}), compose.Choices{})
	if got, want := missingOf(plan), []string{"NORI_TEST_LEAK"}; !slices.Equal(got, want) {
		t.Errorf("these have no value: %q, want %q", got, want)
	}
	for _, v := range plan.Apps[0].Document.Variables {
		if strings.Contains(v.Value.Value(), "leaked") {
			t.Errorf("the variable %s has a value of the process", v.Name)
		}
	}
}

func TestEnvFiles(t *testing.T) {
	t.Parallel()
	const file = `
services:
  web:
    image: nginx
    env_file: [first.env, {path: second.env, required: false}, {path: none.env, required: false}]
    environment: {C: file}
`
	src := source(file, map[string]string{"first.env": "A=1\nB=1\nC=1\n", "second.env": "B='two words' # note\nAPI_TOKEN=abc\n"})
	src.Found["none.env"] = compose.Found{Kind: compose.FoundNothing}
	plan := planOf(t, src, compose.Choices{})
	for name, want := range map[string]string{"A": "1", "B": "two words", "C": "file"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := variable(t, plan, "web", name).Value(); got != want {
				t.Errorf("it is %q, want %q", got, want)
			}
		})
	}
	if got := secretsOf(plan); !slices.Equal(got, []string{"API_TOKEN"}) {
		t.Errorf("the secrets are %q, want API_TOKEN", got)
	}
}

func TestAnEnvFileThatIsNeededAndMissingStopsTheImport(t *testing.T) {
	t.Parallel()
	src := source("services: {web: {image: nginx, env_file: app.env}}", nil)
	src.Found["app.env"] = compose.Found{Kind: compose.FoundNothing}
	plan := convert(t, src, compose.Choices{})
	if want := (finding{"web", "env_file", "app.env", ""}); !want.isIn(plan.Stops) {
		t.Errorf("the import is stopped by %+v, want %+v", plan.Stops, want)
	}
}

func TestAnEnvThatCannotBeUsedStopsTheImport(t *testing.T) {
	t.Parallel()
	source := compose.Source{File: "services: {web: {image: nginx}}", Found: map[string]compose.Found{".env": {Kind: compose.FoundOutside}}}
	if plan, want := convert(t, source, compose.Choices{}), (finding{"", ".env", "leads outside", ""}); !want.isIn(plan.Stops) {
		t.Errorf("the import is stopped by %+v, want %+v", plan.Stops, want)
	}
}

func TestTheOtherFileOfDockerComposeIsADifference(t *testing.T) {
	t.Parallel()
	plan := planOf(t, compose.Source{File: "services: {web: {image: nginx}}", Override: "compose.override.yaml"}, compose.Choices{})
	if want := (finding{"", "", "compose.override.yaml", ""}); !want.isIn(plan.Differences) {
		t.Errorf("the differences are %+v, want %+v", plan.Differences, want)
	}
}

func TestVariablesOfDockerComposeInTheEnvAreADifference(t *testing.T) {
	t.Parallel()
	plan := planOf(t, compose.Source{File: "services: {web: {image: nginx}}", Found: env("COMPOSE_PROFILES=dev")}, compose.Choices{})
	if want := (finding{"", ".env", "COMPOSE_PROFILES", ""}); !want.isIn(plan.Differences) {
		t.Errorf("the differences are %+v, want %+v", plan.Differences, want)
	}
}

func TestTheChoiceOfASecretNamesNoOptionThatDoesNothing(t *testing.T) {
	t.Parallel()
	const (
		ofFile   = "KEY is a secret, because the Compose file has it as one. If it is not, put it in configs of the Compose file"
		ofDollar = "A is a secret, because it has a $ right before another one, and an app of Nori can have that only in a secret. To have it as text, change it in the Compose file"
		fileKey  = "{services: {web: {image: nginx, environment: {KEY: '${KEY}'}, secrets: [KEY]}}, secrets: {KEY: {environment: KEY}}}"
	)
	for name, test := range map[string]struct {
		file, env string
		choices   compose.Choices
		choice    string // of the person
		warning   string // because the file leaves nothing to choose
	}{
		"that a person chose": {
			file: "services: {web: {image: nginx, environment: {PIN: '1234'}}}", choices: compose.Choices{Secrets: []string{"PIN"}},
			choice: "PIN is a secret, because --secret says so",
		},
		"that is a file of an app": {
			file: "{services: {web: {image: nginx, secrets: [KEY]}}, secrets: {KEY: {environment: KEY}}}", env: "KEY=abc", warning: ofFile,
		},
		"that is a file of an app, and a variable of it": {file: fileKey, env: "KEY=abc", warning: ofFile},
		"that is a file, and a variable that is no secret for a person": {
			file: fileKey, env: "KEY=abc", choices: compose.Choices{NotSecrets: []string{"KEY"}}, warning: ofFile,
		},
		"that no app can have as text": {
			file: "services: {web: {image: nginx, environment: {A: '$$${PASSWORD}'}}}", env: "PASSWORD=x", warning: ofDollar,
		},
		"that no app can have as text once a copy is not in it": {
			file: "services: {web: {image: nginx, environment: {A: '$$hunter2hunter2', PASSWORD: hunter2hunter2}}}", warning: ofDollar,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plan := planOf(t, compose.Source{File: test.file, Found: env(test.env)}, test.choices)
			withoutOption := func(findings []compose.Finding) string {
				var texts []string
				for _, found := range aboutKey(findings, "secrets") {
					if len(found.Options) == 0 {
						texts = append(texts, found.Text)
					}
				}
				return strings.Join(texts, "\n")
			}
			if got := withoutOption(plan.Choices); got != test.choice {
				t.Errorf("the choices that name no option are %q, want %q", got, test.choice)
			}
			if got := withoutOption(plan.Warnings); got != test.warning {
				t.Errorf("the warnings are %q, want %q", got, test.warning)
			}
		})
	}
}

// The document would have $${PASSWORD}, which is other text.
func TestASecretAfterADollarCannotBeText(t *testing.T) {
	t.Parallel()
	source := compose.Source{File: "services: {web: {image: x, environment: {A: '$$${PASSWORD}'}}}", Found: env("PASSWORD=x")}
	plan := convert(t, source, compose.Choices{NotSecrets: []string{"A"}})
	if want := (finding{"web", "environment.A", "right before a secret", "--secret A"}); !want.isIn(plan.Stops) {
		t.Errorf("the import is stopped by %+v, want %+v", plan.Stops, want)
	}
	if got := variable(t, planOf(t, source, compose.Choices{NotSecrets: []string{"A"}, Secrets: []string{"A"}}), "web", "A"); got.Value() != "$x" {
		t.Errorf("with the option that the plan names, the app gets %q, want $x", got.Value())
	}
}

func TestAnAddressThatAPersonAcceptsAsTextStaysText(t *testing.T) {
	t.Parallel()
	source := compose.Source{File: "services: {web: {image: x, environment: {URL: '${DB_URL}'}}}", Found: env("DB_URL=postgres://blog:hunter2@db/blog")}
	if want := (finding{"", "secrets", "DB_URL is a secret, because it has an address", "--not-secret DB_URL"}); !want.isIn(planOf(t, source, compose.Choices{}).Choices) {
		t.Fatalf("the plan does not name %q", want.option)
	}
	if got := secretsOf(planOf(t, source, compose.Choices{NotSecrets: []string{"DB_URL"}})); len(got) != 0 {
		t.Errorf("with that option, the secrets are %q, want none", got)
	}
}

func TestThePlanNamesTheOptionThatMakesASecret(t *testing.T) {
	t.Parallel()
	const others, all = "the other variables are not secrets", "no variable is a secret"
	for name, test := range map[string]struct {
		service, env string
		choices      compose.Choices
		want         string // or empty if there is nothing to make a secret
	}{
		"a value in the file":               {service: "environment: {PIN: '1234'}", want: all},
		"a value of the .env":               {service: "environment: {PIN: '${PIN}'}", env: "PIN=1234", want: all},
		"a value of the .env in a command":  {service: "command: 'serve ${PIN}'", env: "PIN=1234", want: all},
		"beside a secret":                   {service: "environment: {PIN: '1234', API_KEY: abc}", want: others},
		"with a secret inside":              {service: "environment: {URL: 'http://web/${API_KEY}'}", env: "API_KEY=abc", want: others},
		"no variables":                      {service: "command: serve"},
		"only secrets":                      {service: "environment: {API_KEY: abc}"},
		"an empty value":                    {service: "environment: {PIN: ''}"},
		"a value that a person looked at":   {service: "environment: {PIN: '1234'}", choices: compose.Choices{NotSecrets: []string{"PIN"}}},
		"the same, from the .env":           {service: "environment: {CODE: '${PIN}'}", env: "PIN=1234", choices: compose.Choices{NotSecrets: []string{"PIN"}}},
		"a value that a person made secret": {service: "environment: {PIN: '1234'}", choices: compose.Choices{Secrets: []string{"PIN"}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plan := planOf(t, compose.Source{File: "services: {web: {image: nginx, " + test.service + "}}", Found: env(test.env)}, test.choices)
			for _, text := range []string{others, all} {
				got := finding{"", "secrets", text + ", so whoever can read the project sees their values", "--secret <variable>"}.isIn(plan.Choices)
				if want := text == test.want; got != want {
					t.Errorf("the plan says that %s: %t, want %t. The choices are %+v", text, got, want, plan.Choices)
				}
			}
		})
	}
}
