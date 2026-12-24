package test

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// The memory budget: the most that each process may use while it is idle, in
// bytes. Nothing else repeats these limits.
const (
	serverBudget = 35_000_000
	agentBudget  = 30_000_000
)

// settleTime is how long after its last work a server counts as idle. It gives the memory
// of a large request back within some seconds, and until then it is not idle yet. Do not
// wait for the memory to be within the budget instead: that would measure while it still
// falls, and would hide a server that takes minutes.
const settleTime = 10 * time.Second

// samples is how many servers a test measures, each with its agent. The same work leaves
// more memory in one process than in another, and each one has to stay within the budget.
const samples = 3

// residentMemory returns how many bytes of memory the process occupies. It
// counts the whole of what the process shares with others, such as the pages of
// the nori binary: on most machines an agent has nobody to share them with.
func (p *process) residentMemory() int {
	p.t.Helper()
	path := fmt.Sprintf("/proc/%d/smaps_rollup", p.cmd.Process.Pid)
	content, err := os.ReadFile(path)
	if err != nil {
		p.t.Fatal(err)
	}
	for line := range strings.Lines(string(content)) {
		var kibibytes int
		if _, err := fmt.Sscanf(line, "Rss: %d kB", &kibibytes); err == nil {
			return kibibytes * 1024
		}
	}
	p.t.Fatalf("%s does not say how much memory nori uses:\n%s", path, content)
	return 0
}

func TestIdleNoriStaysWithinTheMemoryBudget(t *testing.T) {
	t.Parallel()
	if !testsRelease() {
		t.Skip("mise run test:memory measures the binary that is released")
	}
	what := fmt.Sprintf("an idle server and one agent with 5 apps, %v after a plan of the largest size", settleTime)
	checkMemory(t, what, startIdle)
}

// startWithApps starts a server and an agent with 5 apps.
func startWithApps(t *testing.T) (s *server, admin *computer, agent *process) {
	t.Helper()
	s, admin = startServerAndSignIn(t)
	agent = newMachine(t, "5.4.2").join(admin, "web")
	admin.createProject("blog")
	var started []appOperation
	for i := range 5 {
		started = append(started, readJSON[appOperation](admin, "app", "create", fmt.Sprintf("blog/app-%d", i), "--image", "nginx:1.29", "--no-wait"))
	}
	for i := range started {
		waitAtMost(t, operationPatience, "the creation of the app ends", func() bool { return admin.operation(started[i].ID).Result != "running" })
		if o := admin.operation(started[i].ID); o.Result != "succeeded" {
			t.Fatalf("the app was not created: %+v", o)
		}
	}
	return s, admin, agent
}

// startIdle starts a server that did its work, and the agent that did it with it.
func startIdle(t *testing.T) (*server, *process) {
	t.Helper()
	s, admin, agent := startWithApps(t)
	// Nothing that changes nothing takes as much memory as this.
	if plan := admin.planOf(admin.writeCompose(largestCompose())); !plan.Importable {
		t.Fatalf("the stops of the plan are %+v, want none", plan.Stops)
	}
	time.Sleep(settleTime) // nothing tells that a server is idle: this is what idle means here
	return s, agent
}

func TestIdleNoriWithLargeSecretsStaysWithinTheMemoryBudget(t *testing.T) {
	t.Parallel()
	if !testsRelease() {
		t.Skip("mise run test:memory measures the binary that is released")
	}
	what := fmt.Sprintf("an idle server and one agent with 6 apps, %v after one of them got 4 secrets of the largest size", settleTime)
	checkMemory(t, what, startWithLargeSecrets)
}

// startWithLargeSecrets starts a server and an agent that gave an app as many bytes of
// secrets in files as an app can have.
func startWithLargeSecrets(t *testing.T) (*server, *process) {
	t.Helper()
	s, admin, agent := startWithApps(t)
	arguments := []string{"blog/large", "--image", "nginx:1.29"}
	for i := range 4 {
		name := fmt.Sprintf("LARGE_%d", i)
		admin.createSecret("blog/"+name, strings.Repeat("walrus-7", 32<<10))
		arguments = append(arguments, "--secret-file", name+":/run/secrets/"+name)
	}
	admin.createdApp(arguments[0], arguments[1:]...)
	time.Sleep(settleTime) // as in startIdle
	return s, agent
}

func TestNoriAfterTheLargestDocumentStaysWithinTheMemoryBudget(t *testing.T) {
	t.Parallel()
	if !testsRelease() {
		t.Skip("mise run test:memory measures the binary that is released")
	}
	what := fmt.Sprintf("a server and an agent, %v after an app got the largest document twice", settleTime)
	checkMemory(t, what, startAfterTheLargestDocument)
}

// startAfterTheLargestDocument starts a server and an agent that created an app with a
// document of the largest size, and changed it to another one.
func startAfterTheLargestDocument(t *testing.T) (*server, *process) {
	t.Helper()
	s, admin := startServerAndSignIn(t)
	web := newMachine(t, "5.4.2")
	agent := web.join(admin, "web")
	admin.createProject("blog")
	document, tool := largestDocumentOf(t), newTool(t, s)
	tool.createLarge(web, "web", document)
	created := readJSON[app](admin, "app", "show", "blog/web")
	tool.waitForLarge(web, tool.replace(created, strings.Replace(document, "nginx:1.29", "nginx:1.28", 1)))
	time.Sleep(settleTime) // as in startIdle
	return s, agent
}

func TestNoriAfterTheLargestImportStaysWithinTheMemoryBudget(t *testing.T) {
	t.Parallel()
	if !testsRelease() {
		t.Skip("mise run test:memory measures the binary that is released")
	}
	what := fmt.Sprintf("a server and an agent, %v after an import of the largest size", settleTime)
	checkMemory(t, what, startAfterTheLargestImport)
}

// startAfterTheLargestImport starts a server and an agent that imported a project of the
// largest size, which the command followed to its end.
func startAfterTheLargestImport(t *testing.T) (*server, *process) {
	t.Helper()
	s, admin := startServerAndSignIn(t)
	agent := newMachine(t, "5.4.2").join(admin, "web")
	text, beside := largestCompose()
	if r := admin.importsCompose(text, beside); r.exitCode != 0 {
		t.Fatalf("import exited with %d: %s", r.exitCode, r.stderr)
	}
	time.Sleep(settleTime) // as in startIdle
	return s, agent
}

func TestNoriWithSlowFollowersStaysWithinTheMemoryBudget(t *testing.T) {
	t.Parallel()
	if !testsRelease() {
		t.Skip("mise run test:memory measures the binary that is released")
	}
	what := fmt.Sprintf("a server and an agent while %d callers follow a log of 20 MB and do not read it", maxFollowers)
	checkMemory(t, what, startWithSlowFollowers)
}

// startWithSlowFollowers starts a server and an agent that send a log to callers that do
// not read it.
func startWithSlowFollowers(t *testing.T) (*server, *process) {
	t.Helper()
	s, admin := startServerAndSignIn(t)
	web := newMachine(t, "5.4.2")
	agent := web.join(admin, "web")
	admin.createProject("blog")
	created := admin.createdApp("blog/web")
	for range maxFollowers {
		newTool(t, s).follow("HTTP/2", "Bearer "+s.token()) // nothing reads the answer
	}
	waitUntil(t, "the machine follows the log for each of them", func() bool { return web.followers() == maxFollowers })
	lines := make([]written, 20_000)
	for i := range lines {
		lines[i].text = strings.Repeat("x", 1000)
	}
	web.appWrites(created.ID, lines...)
	t.Cleanup(func() { // once the memory was measured
		if n := web.followers(); n != maxFollowers {
			t.Errorf("only %d of the %d still follow the log, so nothing was measured", n, maxFollowers)
		}
	})
	return s, agent
}

// checkMemory checks that servers and their agents stay within the budget for some
// seconds, each from when prepare returns it.
func checkMemory(t *testing.T, what string, prepare func(*testing.T) (*server, *process)) {
	t.Helper()
	var mu sync.Mutex
	var servers, agents []int
	t.Cleanup(func() { // after every sample, and also when one is above its limit
		if len(servers) == 0 {
			return
		}
		summary := "### Memory of " + what + "\n\n| Process | Highest | Lowest | Limit |\n| --- | --- | --- | --- |\n"
		row := func(process string, uses []int, budget int) {
			summary += fmt.Sprintf("| %s | %s | %s | %s |\n", process, megabytes(slices.Max(uses)), megabytes(slices.Min(uses)), megabytes(budget))
		}
		row("server", servers, serverBudget)
		row("agent", agents, agentBudget)
		addToSummary(t, summary)
	})
	for i := range samples {
		t.Run(fmt.Sprint(i+1), func(t *testing.T) {
			t.Parallel()
			s, agent := prepare(t)
			// Nothing tells that memory will not grow any more, so this waits only to
			// catch what grows while nothing changes. The highest value counts.
			var serverUse, agentUse int
			for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
				serverUse = max(serverUse, s.residentMemory())
				agentUse = max(agentUse, agent.residentMemory())
			}
			mu.Lock()
			servers, agents = append(servers, serverUse), append(agents, agentUse)
			mu.Unlock()

			t.Logf("the server uses %s, and the agent %s", megabytes(serverUse), megabytes(agentUse))
			if serverUse > serverBudget {
				t.Errorf("the server uses %s, above its limit of %s", megabytes(serverUse), megabytes(serverBudget))
			}
			if agentUse > agentBudget {
				t.Errorf("the agent uses %s, above its limit of %s", megabytes(agentUse), megabytes(agentBudget))
			}
		})
	}
}

// largestCompose returns a Compose file and what is beside it, with almost as much as
// nori sends.
func largestCompose() (text string, beside map[string]string) {
	text, beside = "services:\n", map[string]string{}
	for i := range 16 {
		text += fmt.Sprintf("  app-%d: {image: nginx, volumes: ['./file-%d:/file']}\n", i, i)
		beside[fmt.Sprintf("file-%d", i)] = strings.Repeat("a line of text\n", 17_000)
	}
	return text, beside
}

func megabytes(bytes int) string { return fmt.Sprintf("%.2f MB", float64(bytes)/1e6) }

// addToSummary adds Markdown to the page that GitHub shows for a run of CI. It
// does nothing anywhere else.
func addToSummary(t *testing.T, markdown string) {
	t.Helper()
	path := os.Getenv("GITHUB_STEP_SUMMARY")
	if path == "" {
		return
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.WriteString(markdown); err != nil {
		t.Fatal(err)
	}
}
