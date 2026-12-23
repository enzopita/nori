package compose_test

import (
	"cmp"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/compose"
)

// jobsOf returns the names of the apps of a plan that are jobs.
func jobsOf(plan compose.Plan) []string {
	var names []string
	for i := range plan.Apps {
		if plan.Apps[i].Document.Job {
			names = append(names, plan.Apps[i].Name)
		}
	}
	return names
}

func TestJobs(t *testing.T) {
	t.Parallel()
	const waits = "services: {web: {image: web, depends_on: {init: {condition: service_completed_successfully}}}, init: {image: init}}"
	for name, test := range map[string]struct {
		file    string
		choices compose.Choices
		want    []string
		choice  finding
	}{
		"a service that another one waits to end": {waits, compose.Choices{}, []string{"init"}, finding{"init", "", "web waits for it", "--not-job init"}},
		"a service that does not start again": {
			`services: {init: {image: init, restart: "no"}}`, compose.Choices{}, []string{"init"}, finding{"init", "", "restart says", "--not-job init"},
		},
		"the same, as Swarm says it": {
			"services: {init: {image: init, deploy: {restart_policy: {condition: none}}}}",
			compose.Choices{},
			[]string{"init"},
			finding{"init", "", "deploy.restart_policy says", "--not-job init"},
		},
		"a service that a person chose": {
			"services: {init: {image: init}}", compose.Choices{Jobs: []string{"init"}}, []string{"init"}, finding{"init", "", "--job says so", ""},
		},
		"not one that a person corrected": {`services: {init: {image: init, restart: "no"}}`, compose.Choices{NotJobs: []string{"init"}}, nil, finding{}},
		"not one that starts again":       {"services: {web: {image: web, restart: always}}", compose.Choices{}, nil, finding{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plan := planOf(t, source(test.file, nil), test.choices)
			if got := jobsOf(plan); !slices.Equal(got, test.want) {
				t.Errorf("the jobs are %q, want %q", got, test.want)
			}
			if test.choice.text != "" && !test.choice.isIn(plan.Choices) {
				t.Errorf("the choices are %+v, want %+v", plan.Choices, test.choice)
			}
			// It would still be a job, because --job says so too.
			if works := len(test.choices.Jobs) == 0; !works && (finding{"init", "", "", "--not-job init"}).isIn(plan.Choices) {
				t.Errorf("the plan names --not-job init, which would do nothing")
			}
		})
	}
	t.Run("not one that others wait for", func(t *testing.T) {
		t.Parallel()
		plan := convert(t, source(waits, nil), compose.Choices{NotJobs: []string{"init"}})
		if want := (finding{"web", "depends_on", "only a job ends", "--job init"}); !want.isIn(plan.Stops) {
			t.Errorf("the import is stopped by %+v, want %+v", plan.Stops, want)
		}
	})
}

// As in Compose, restart says nothing about a service whose deploy has a restart policy.
func TestTheRestartPolicyOfDeployGoesOverRestart(t *testing.T) {
	t.Parallel()
	const (
		always    = "Nori decides when an app starts again: always, unless someone stops it"
		ofDeploy  = "it becomes a job, which runs once, because deploy.restart_policy says that it does not start again"
		ofRestart = "it becomes a job, which runs once, because restart says that it does not start again"
		unclear   = "the file does not say whether these end by themselves, so each becomes an app, which runs all the time: db. If one ends, make it a job"
	)
	inDeploy := []compose.Finding{{Service: "db", Key: "deploy.restart_policy", Text: always}}
	leftOut := compose.Finding{Service: "db", Key: "healthcheck", Text: "it is left out, because a job runs until it ends, and nothing checks it before that"}
	job := func(text string, options ...string) []compose.Finding {
		return []compose.Finding{{Service: "db", Text: text, Options: options}}
	}
	for name, test := range map[string]struct {
		policies    string
		waits       string // condition of the service that needs it, or service_started
		choices     compose.Choices
		isJob       bool
		differences []compose.Finding // about it, besides its health check
		choice      []compose.Finding // about it, or about what restart does not say
	}{
		"no, and any": {policies: `restart: "no", deploy: {restart_policy: {condition: any}}`, differences: inDeploy},
		"any, and no": {policies: `deploy: {restart_policy: {condition: any}}, restart: "no"`, differences: inDeploy},
		"always, and none": {
			policies: "restart: always, deploy: {restart_policy: {condition: none}}", isJob: true, choice: job(ofDeploy, "--not-job db"),
		},
		"none, and always": {
			policies: "deploy: {restart_policy: {condition: none}}, restart: always", isJob: true, choice: job(ofDeploy, "--not-job db"),
		},
		"always, and any": {policies: "restart: always, deploy: {restart_policy: {condition: any}}", differences: inDeploy},
		"no, and none": {
			policies: `restart: "no", deploy: {restart_policy: {condition: none}}`, isJob: true, choice: job(ofDeploy, "--not-job db"),
		},
		"no, and one without a condition": {policies: `restart: "no", deploy: {restart_policy: {delay: 5s}}`, differences: inDeploy},
		"no, and one with nothing":        {policies: `restart: "no", deploy: {restart_policy: {}}`, differences: inDeploy},
		"always, and on-failure": {
			policies: "restart: always, deploy: {restart_policy: {condition: on-failure}}", differences: inDeploy,
			choice: []compose.Finding{{Key: "restart", Text: unclear, Options: []string{"--job db"}}},
		},
		"no, and a deploy without one": {
			policies: `restart: "no", deploy: {replicas: 1}`, isJob: true, choice: job(ofRestart, "--not-job db"),
		},
		"always, and a deploy without one": {
			policies: "restart: always, deploy: {replicas: 1}", differences: []compose.Finding{{Service: "db", Key: "restart", Text: always}},
		},
		"one that another service waits to end": {
			policies: `restart: "no", deploy: {restart_policy: {condition: any}}`, waits: "service_completed_successfully", isJob: true,
			differences: inDeploy, choice: job("it becomes a job, which runs once, because web waits for it to end well", "--not-job db"),
		},
		"one that --job makes a job": {
			policies: `restart: "no", deploy: {restart_policy: {condition: any}}`, choices: compose.Choices{Jobs: []string{"db"}}, isJob: true,
			differences: inDeploy, choice: job("it becomes a job, which runs once, because --job says so"),
		},
		"one that --not-job keeps an app": {
			policies: "restart: always, deploy: {restart_policy: {condition: none}}", choices: compose.Choices{NotJobs: []string{"db"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			file := "services: {db: {image: postgres, healthcheck: {test: pg_isready}, " + test.policies + "}, " +
				"web: {image: web, restart: always, depends_on: {db: {condition: " + cmp.Or(test.waits, "service_started") + "}}}}"
			plan := planOf(t, source(file, nil), test.choices)
			db := appOf(t, plan, "db").Document
			if db.Job != test.isJob {
				t.Errorf("it is a job: %t, want %t", db.Job, test.isJob)
			}
			if hasCheck := db.HealthCheck != nil; hasCheck == test.isJob {
				t.Errorf("it keeps its health check: %t, want %t", hasCheck, !test.isJob)
			}
			until, differences := app.UntilStarted, test.differences
			if test.isJob {
				until, differences = app.UntilEndedWell, append(slices.Clone(differences), leftOut)
			}
			if got, want := appOf(t, plan, "web").Document.Dependencies, []app.Dependency{{App: "db", Until: until}}; !slices.Equal(got, want) {
				t.Errorf("web waits for %v, want %v", got, want)
			}
			if got := aboutService(plan.Differences, "db"); !reflect.DeepEqual(got, differences) {
				t.Errorf("the differences are %+v, want %+v", got, differences)
			}
			if got := append(aboutService(plan.Choices, "db"), aboutKey(plan.Choices, "restart")...); !reflect.DeepEqual(got, test.choice) {
				t.Errorf("the choices are %+v, want %+v", got, test.choice)
			}
		})
	}
}

func TestThePlanNamesTheOptionThatMakesAJob(t *testing.T) {
	t.Parallel()
	const file = `
services:
  always: {image: web, restart: always}
  chosen: {image: web, restart: "no"}
  init: {image: init}
  retried: {image: init, restart: on-failure}
  swarm: {image: web, deploy: {restart_policy: {condition: any}}}
  unless: {image: web, restart: unless-stopped}
`
	const text = "the file does not say whether these end by themselves, so each becomes an app, which runs all the time: init, retried. If one ends, make it a job"
	plan := planOf(t, source(file, nil), compose.Choices{NotJobs: []string{"chosen"}})
	for _, option := range []string{"--job init", "--job retried"} {
		if want := (finding{"", "restart", text, option}); !want.isIn(plan.Choices) {
			t.Errorf("the choices are %+v, want %+v", plan.Choices, want)
		}
	}
	t.Run("only if there is one", func(t *testing.T) {
		t.Parallel()
		plan := planOf(t, source(file, nil), compose.Choices{Jobs: []string{"init", "retried"}})
		if places := aboutKey(plan.Choices, "restart"); len(places) != 0 {
			t.Errorf("the plan says %+v, want nothing about it", places)
		}
	})
}

// aboutKey returns the findings about an option.
func aboutKey(findings []compose.Finding, key string) []compose.Finding {
	var found []compose.Finding
	for _, one := range findings {
		if one.Key == key {
			found = append(found, one)
		}
	}
	return found
}

// aboutService returns the findings about a service.
func aboutService(findings []compose.Finding, service string) []compose.Finding {
	var found []compose.Finding
	for _, one := range findings {
		if one.Service == service {
			found = append(found, one)
		}
	}
	return found
}

func TestDependencies(t *testing.T) {
	t.Parallel()
	const file = `
services:
  a-web:
    image: web
    depends_on: {db: {condition: service_healthy, restart: true}, migrate: {condition: service_completed_successfully}, redis: {condition: service_started}}
  migrate: {image: web, depends_on: [db]}
  db: {image: postgres, healthcheck: {test: pg_isready}}
  redis: {image: redis}
`
	plan := planOf(t, source(file, nil), compose.Choices{})
	if got, want := fmt.Sprint(appOf(t, plan, "a-web").Document.Dependencies), "[{db healthy} {migrate ended-well} {redis started}]"; got != want {
		t.Errorf("web waits for %s, want %s", got, want)
	}
	var order []string
	for i := range plan.Apps {
		order = append(order, plan.Apps[i].Name)
	}
	if want := []string{"db", "migrate", "redis", "a-web"}; !slices.Equal(order, want) {
		t.Errorf("the apps are in the order %q, want %q", order, want)
	}
	if want := (finding{"a-web", "depends_on", "restart of db", ""}); !want.isIn(plan.Differences) {
		t.Errorf("the differences are %+v, want %+v", plan.Differences, want)
	}
}

func TestServiceThatNeedsMoreOthersThanAnAppCanStopsTheImport(t *testing.T) {
	t.Parallel()
	var needed, services strings.Builder
	for i := range 101 {
		fmt.Fprintf(&needed, "s%d, ", i)
		fmt.Fprintf(&services, "  s%d: {image: nginx}\n", i)
	}
	file := fmt.Sprintf("services:\n  web: {image: nginx, depends_on: [%s]}\n%s", strings.TrimSuffix(needed.String(), ", "), services.String())
	plan := convert(t, source(file, nil), compose.Choices{})
	if want := (finding{"web", "depends_on", "at most 100 others", ""}); !want.isIn(plan.Stops) {
		t.Errorf("the import is stopped by %+v, want %+v", plan.Stops, want)
	}
}

func TestWithout(t *testing.T) {
	t.Parallel()
	const file = `
services:
  proxy: {image: traefik, network_mode: host, ports: ["${PROXY_PORT}:80"]}
  web: {image: web, depends_on: {db: {condition: service_started}, proxy: {condition: service_started, required: false}}}
  db: {image: postgres}
`
	t.Run("leaves a service out", func(t *testing.T) {
		t.Parallel()
		plan := planOf(t, source(file, nil), compose.Choices{Without: []string{"proxy"}})
		if len(plan.Apps) != 2 {
			t.Errorf("the plan has %d apps, want 2", len(plan.Apps))
		}
	})
	t.Run("not one that another one needs", func(t *testing.T) {
		t.Parallel()
		plan := convert(t, source(file, nil), compose.Choices{Without: []string{"proxy", "db"}})
		if want := (finding{"web", "depends_on", "--without leaves out", "--without web"}); !want.isIn(plan.Stops) {
			t.Errorf("the import is stopped by %+v, want %+v", plan.Stops, want)
		}
	})
}

// Whoever shows a plan and then imports it compares both.
func TestThePlanOfTheSameFileIsTheSame(t *testing.T) {
	t.Parallel()
	const file = `
services:
  a: {image: a, environment: {KEY: one, B: "${B}"}, volumes: ["xx:/x", "./y:/y"], ports: ["80", "81"], depends_on: [c, b]}
  b: {image: b, environment: {KEY: two, C: "${B}"}, volumes: ["xx:/x", "zz:/z"], ports: ["80", "81"]}
  c: {image: c, environment: {KEY: three}, networks: {n: {aliases: [d, e]}, m: }}
volumes: {xx: , zz: {labels: {a: b}, external: true}}
`
	src := compose.Source{File: file, Found: envAnd("B=1", "y", compose.FoundNothing)}
	first := fmt.Sprintf("%+v", planOf(t, src, compose.Choices{}))
	for range 50 {
		if again := fmt.Sprintf("%+v", planOf(t, src, compose.Choices{})); again != first {
			t.Fatalf("the plan was\n%s\nand is\n%s", first, again)
		}
	}
}

func TestWhatAJobDoesNotHaveIsADifference(t *testing.T) {
	t.Parallel()
	const file = `
services:
  web: {image: web, restart: always, depends_on: [migrate, off]}
  migrate: {image: tool, restart: "no", healthcheck: {test: check}}
  off: {image: tool, restart: "no", healthcheck: {disable: true}}
`
	plan := planOf(t, source(file, nil), compose.Choices{})

	checkDocument(t, plan, "migrate", app.Document{Image: "tool", Job: true})
	checkDocument(t, plan, "off", app.Document{Image: "tool", Job: true})
	checkDocument(t, plan, "web", app.Document{Image: "web", Dependencies: []app.Dependency{
		{App: "migrate", Until: app.UntilEndedWell}, {App: "off", Until: app.UntilEndedWell},
	}})
	for _, want := range []finding{
		{"migrate", "healthcheck", "a job runs until it ends", ""},
		{"web", "depends_on", "it waits until the job migrate ends well", ""},
	} {
		if !want.isIn(plan.Differences) {
			t.Errorf("the differences are %+v, want %+v", plan.Differences, want)
		}
	}
	if shown := appOf(t, plan, "migrate").Document.HealthCheck; shown != nil {
		t.Errorf("the plan shows the check %+v of a job, want none", shown)
	}
	t.Run("only if something is lost", func(t *testing.T) {
		t.Parallel()
		if (finding{"off", "healthcheck", "", ""}).isIn(plan.Differences) {
			t.Errorf("the differences are %+v, want none about a check that the file disables", plan.Differences)
		}
	})
}

// The plan says once what is wrong with a healthcheck, and one that only says that it is not
// disabled is none.
func TestWaitingForAServiceWithoutAUsableCheck(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		check string
		want  string // the only thing that stops the import
	}{
		"none":                   {"null", "db to be healthy, and that service has no healthcheck"},
		"one that says nothing":  {"{disable: false}", "db to be healthy, and that service has no healthcheck"},
		"one that is disabled":   {"{disable: true}", "db to be healthy, and that service has no healthcheck"},
		"one that is not valid":  {"{test: [curl, a]}", "test"},
		"one with something new": {"{test: a, mystery: 5}", "Nori does not know this option"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			file := "services: {web: {image: web, depends_on: {db: {condition: service_healthy}}}, db: {image: postgres, healthcheck: " + test.check + "}}"
			plan := convert(t, source(file, nil), compose.Choices{})
			if len(plan.Stops) != 1 {
				t.Fatalf("the import is stopped by %+v, want one reason", plan.Stops)
			}
			if got := plan.Stops[0].Key + " " + plan.Stops[0].Text; !strings.Contains(got, test.want) {
				t.Errorf("the import is stopped by %q, want %q", got, test.want)
			}
		})
	}
}

func TestNothingWaitsForAJobToBeHealthy(t *testing.T) {
	t.Parallel()
	const file = `
services:
  web: {image: web, depends_on: {db: {condition: service_healthy}}}
  db: {image: postgres, restart: "no", healthcheck: {test: pg_isready}}
`
	plan := convert(t, source(file, nil), compose.Choices{})
	if want := (finding{"web", "depends_on", "db becomes a job", "--not-job db"}); !want.isIn(plan.Stops) {
		t.Errorf("the import is stopped by %+v, want %+v", plan.Stops, want)
	}
	t.Run("and it works if it is no job", func(t *testing.T) {
		t.Parallel()
		planOf(t, source(file, nil), compose.Choices{NotJobs: []string{"db"}})
	})
}
