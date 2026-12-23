package compose_test

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/enzopita/nori/internal/compose"
)

// withMounts is a Compose file with a service that has something besides its image, and with
// two files that it can have: a secret with a password and a configuration.
func withMounts(service, values string) compose.Source {
	return compose.Source{
		File: "{services: {web: {image: nginx, " + service + "}}, secrets: {pw: {content: hunter2hunter2}}, configs: {app: {content: a}}, volumes: {data: }}",
		Found: map[string]compose.Found{
			".env": envFile(values), "app.env": envFile(values), "key.pem": {Kind: compose.FoundFile, Content: "b"},
		},
	}
}

// A variable such as POSTGRES_PASSWORD_FILE has the path of a secret, and no secret.
func TestThePathOfAFileOfTheServiceIsNoSecret(t *testing.T) {
	t.Parallel()
	const path = "/run/secrets/pw"
	for name, test := range map[string]struct {
		service, values string
		variable        string // or DB_PASSWORD_FILE
		value, shown    string // or path
	}{
		"in a mapping":                 {service: "environment: {DB_PASSWORD_FILE: /run/secrets/pw}, secrets: [pw]"},
		"in a list":                    {service: "environment: ['DB_PASSWORD_FILE=/run/secrets/pw'], secrets: [pw]"},
		"with a name in another case":  {service: "environment: {db_password_File: /run/secrets/pw}, secrets: [pw]", variable: "db_password_File"},
		"at another path":              {service: "environment: {DB_PASSWORD_FILE: /etc/pw}, secrets: [{source: pw, target: /etc/pw}]", value: "/etc/pw", shown: "/etc/pw"},
		"of a config":                  {service: "environment: {DB_PASSWORD_FILE: /etc/app}, configs: [{source: app, target: /etc/app}]", value: "/etc/app", shown: "/etc/app"},
		"of a file beside the Compose": {service: "environment: {DB_PASSWORD_FILE: /etc/key.pem}, volumes: ['./key.pem:/etc/key.pem']", value: "/etc/key.pem", shown: "/etc/key.pem"},
		"of a neutral variable":        {service: "environment: {DB_PASSWORD_FILE: '${WHERE}'}, secrets: [pw]", values: "WHERE=" + path, shown: "${WHERE}"},
		"of the same variable":         {service: "environment: {DB_PASSWORD_FILE: '${DB_PASSWORD_FILE}'}, secrets: [pw]", values: "DB_PASSWORD_FILE=" + path, shown: "${DB_PASSWORD_FILE}"},
		"without a value in the file":  {service: "environment: [DB_PASSWORD_FILE], secrets: [pw]", values: "DB_PASSWORD_FILE=" + path, shown: "${DB_PASSWORD_FILE}"},
		"as a default":                 {service: "environment: {DB_PASSWORD_FILE: '${DB_PASSWORD_FILE:-/run/secrets/pw}'}, secrets: [pw]"},
		"in a file of variables":       {service: "env_file: app.env, secrets: [pw]", values: "DB_PASSWORD_FILE=" + path, shown: "${DB_PASSWORD_FILE}"},
		"over a file of variables":     {service: "env_file: app.env, environment: {DB_PASSWORD_FILE: /run/secrets/pw}, secrets: [pw]", values: "DB_PASSWORD_FILE=swordfish-9"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if test.variable == "" {
				test.variable = "DB_PASSWORD_FILE"
			}
			if test.value == "" {
				test.value = path
			}
			if test.shown == "" {
				test.shown = path
			}
			plan := planOf(t, withMounts(test.service, test.values), compose.Choices{})
			got := variable(t, plan, "web", test.variable)
			if got.Shown() != test.shown {
				t.Errorf("the plan shows %q, want %q", got.Shown(), test.shown)
			}
			if created := appOf(t, plan, "web").Created.Variables[test.variable]; created != test.value {
				t.Errorf("the app is created with %q, want %q", created, test.value)
			}
			if secrets := slices.DeleteFunc(secretsOf(plan), func(name string) bool { return name == "pw" }); len(secrets) != 0 {
				t.Errorf("the project also has the secrets %q", secrets)
			}
			for _, choice := range plan.Choices {
				if strings.Contains(fmt.Sprint(choice), test.variable) {
					t.Errorf("the plan has a choice about it: %+v", choice)
				}
			}
			if shown := fmt.Sprintf("%+v", plan.Apps); strings.Contains(shown, "hunter2") {
				t.Errorf("the plan shows the password: %s", shown)
			}
		})
	}
}

func TestWhatIsNotThePathOfAFileOfTheServiceStaysASecret(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		service, values string
		choices         compose.Choices
		secret          string // that the project has, or DB_PASSWORD_FILE
	}{
		"a password":                   {service: "environment: {DB_PASSWORD_FILE: swordfish-9}, secrets: [pw]"},
		"the start of the path":        {service: "environment: {DB_PASSWORD_FILE: /run/secrets/p}, secrets: [pw]"},
		"the path and more":            {service: "environment: {DB_PASSWORD_FILE: /run/secrets/pw/}, secrets: [pw]"},
		"the path and a space":         {service: "environment: {DB_PASSWORD_FILE: '/run/secrets/pw '}, secrets: [pw]"},
		"a secret that it lacks":       {service: "environment: {DB_PASSWORD_FILE: /run/secrets/pw}"},
		"a volume":                     {service: "environment: {DB_PASSWORD_FILE: /data}, volumes: ['data:/data']"},
		"a path beside the Compose":    {service: "environment: {DB_PASSWORD_FILE: ./key.pem}, volumes: ['./key.pem:/etc/key.pem']"},
		"a name without the end":       {service: "environment: {DB_PASSWORD_PATH: /run/secrets/pw}, secrets: [pw]", secret: "DB_PASSWORD_PATH"},
		"what a person says":           {service: "environment: {DB_PASSWORD_FILE: /run/secrets/pw}, secrets: [pw]", choices: compose.Choices{Secrets: []string{"DB_PASSWORD_FILE"}}},
		"of a variable with a secret":  {service: "environment: {DB_PASSWORD_FILE: '${TOKEN}'}, secrets: [pw]", values: "TOKEN=/run/secrets/pw", secret: "TOKEN"},
		"a password over the path":     {service: "env_file: app.env, environment: {DB_PASSWORD_FILE: swordfish-9}, secrets: [pw]", values: "DB_PASSWORD_FILE=/run/secrets/pw"},
		"a path with a secret in it":   {service: "environment: {DB_PASSWORD_FILE: /etc/swordfish-9, TOKEN: swordfish-9}, configs: [{source: app, target: /etc/swordfish-9}]", secret: "TOKEN"},
		"a neutral one used for a key": {service: "environment: {DB_PASSWORD_FILE: '${WHERE}', API_KEY: '${WHERE}'}, secrets: [pw]", values: "WHERE=/run/secrets/pw", secret: "WHERE"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if test.secret == "" {
				test.secret = "DB_PASSWORD_FILE"
			}
			plan := planOf(t, withMounts(test.service, test.values), test.choices)
			if secrets := secretsOf(plan); !slices.Contains(secrets, test.secret) {
				t.Errorf("the secrets are %q, want %s too", secrets, test.secret)
			}
			if shown := fmt.Sprintf("%+v", plan.Apps); strings.Contains(shown, "swordfish-9") {
				t.Errorf("the plan shows the secret: %s", shown)
			}
		})
	}
}

// Each service decides for itself, and what one has does not hide the path in another.
func TestAPathIsOfTheServiceThatHasTheFile(t *testing.T) {
	t.Parallel()
	const file = `
services:
  db: {image: postgres, environment: {DB_PASSWORD_FILE: /run/secrets/pw}, secrets: [pw]}
  web: {image: nginx, environment: {DB_PASSWORD_FILE: /run/secrets/pw}}
secrets: {pw: {content: hunter2hunter2}}
`
	plan := planOf(t, source(file, nil), compose.Choices{})
	if got, want := variable(t, plan, "db", "DB_PASSWORD_FILE").Shown(), "/run/secrets/pw"; got != want {
		t.Errorf("db shows %q, want %q", got, want)
	}
	if got, want := variable(t, plan, "web", "DB_PASSWORD_FILE").Shown(), "${DB_PASSWORD_FILE}"; got != want {
		t.Errorf("web shows %q, want %q", got, want)
	}
	if got, want := secretsOf(plan), []string{"DB_PASSWORD_FILE", "pw"}; !slices.Equal(got, want) {
		t.Errorf("the secrets are %q, want %q", got, want)
	}
}

func TestThePathOfAFileCanBeNoSecretBecauseAPersonSaysSo(t *testing.T) {
	t.Parallel()
	plan := planOf(t, withMounts("environment: {DB_PASSWORD_FILE: /run/secrets/pw}, secrets: [pw]", ""), compose.Choices{NotSecrets: []string{"DB_PASSWORD_FILE"}})
	if got, want := secretsOf(plan), []string{"pw"}; !slices.Equal(got, want) {
		t.Errorf("the secrets are %q, want %q", got, want)
	}
}

// Without a value, nothing says that it would be the path.
func TestAMissingPathOfAFileIsAskedForAsASecret(t *testing.T) {
	t.Parallel()
	source := withMounts("environment: {DB_PASSWORD_FILE: '${DB_PASSWORD_FILE}'}, secrets: [pw]", "")
	plan := compose.Convert(source, compose.Choices{}, compose.Machine{Architecture: "amd64"})
	want := []compose.Missing{{Name: "DB_PASSWORD_FILE", Secret: true, Services: []string{"web"}}}
	if !reflect.DeepEqual(plan.Missing, want) {
		t.Errorf("what is missing is %+v, want %+v", plan.Missing, want)
	}
}
