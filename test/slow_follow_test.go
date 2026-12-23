package test

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/enzopita/nori/test/hostile"
)

const followPath = "/api/v1/projects/blog/apps/web/logs/follow"

// slowLimit is how long a caller that follows a log can stop reading. The server hangs
// up on one that still does not read after answerLimit, as with any other answer.
const slowLimit = 20 * time.Second

// follow follows the log of blog/web as a tool does, over a protocol, for as long as
// the test wants.
func (tool *tool) follow(protocol, authorization string) *http.Response {
	tool.t.Helper()
	tool.http.Timeout = 0
	if protocol == "HTTP/2" {
		tool.http.Transport = newHTTP2Transport()
	}
	tool.t.Cleanup(tool.http.CloseIdleConnections)
	return tool.call(http.MethodGet, followPath, authorization)
}

// logRecord is what the API sends to who follows a log.
type logRecord struct {
	Line *logLine `json:"line"`
	End  *failure `json:"end"`
}

func parseRecord(t *testing.T, text string) logRecord {
	t.Helper()
	var record logRecord
	if err := json.Unmarshal([]byte(text), &record); err != nil {
		t.Fatalf("%q is not a record in JSON: %v", text, err)
	}
	return record
}

func TestFollowingHasNoTimeLimit(t *testing.T) {
	t.Parallel()
	s, admin, web, created := startServerWithApp(t)
	received := map[string]*bufio.Reader{}
	for _, protocol := range []string{"HTTP/1.1", "HTTP/2"} {
		response := newTool(t, s).follow(protocol, "Bearer "+s.token())
		if response.Proto != protocol && response.Proto != protocol+".0" {
			t.Fatalf("the server speaks %s, want %s", response.Proto, protocol)
		}
		if got, want := response.Header.Get("Content-Type"), "application/x-ndjson"; got != want {
			t.Errorf("the answer is %q, want %q", got, want)
		}
		received[protocol] = bufio.NewReader(response.Body)
	}
	command := admin.followsLogs()
	waitUntil(t, "the machine follows the log three times", func() bool { return web.followers() == 3 })
	web.appWrites(created.ID, written{text: "early"})
	command.waitForOutput("early\n")

	// Only time shows that there is no limit. This is more than every limit of the
	// server and of the client, and nothing arrives meanwhile.
	time.Sleep(answerLimit + 2*time.Second)
	web.appWrites(created.ID, written{text: "late"})
	command.waitForOutput("early\nlate\n")
	for protocol, lines := range received {
		for _, want := range []string{"early", "late"} {
			text, err := lines.ReadString('\n')
			if err != nil {
				t.Fatalf("over %s, the answer ended before %q: %v", protocol, want, err)
			}
			if record := parseRecord(t, text); record.Line == nil || record.Line.Text != want {
				t.Errorf("over %s, the server sent %s, want the line %q", protocol, text, want)
			}
		}
	}
}

// machineThatNeverStopsWriting connects a machine whose app blog/web writes as fast as
// the server takes it.
func machineThatNeverStopsWriting(t *testing.T) (*server, *computer) {
	t.Helper()
	line := fmt.Sprintf(`{"at":"2026-01-01T00:00:00Z","stream":"stdout","text":%q,"operation":"aaaaaaaaaaaa","container":"0123456789ab"}`+"\n",
		base64.StdEncoding.EncodeToString([]byte(strings.Repeat("x", 1000))))
	return machineThatWritesLog(t, func(server io.Writer) {
		for {
			if _, err := io.WriteString(server, line); err != nil {
				return
			}
		}
	})
}

// machineThatWritesLog connects a machine that someone else controls, with the app
// blog/web, which says this while the server follows the log of the app.
func machineThatWritesLog(t *testing.T, writesLog func(server io.Writer)) (*server, *computer) {
	t.Helper()
	const created = `{"steps":["downloading"],"outcome":{"result":"succeeded","applied":true,"image":"docker.io/library/nginx@` + digestOfImage + `","unit":{"digest":"` + digestOfUnit + `","starts":true}}}`
	s, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	t.Cleanup(connectHostile(t, s, &hostile.Machine{
		Certificate: admin.joinByHand(s, "web"),
		Answers:     map[string]string{hostile.Description: hostile.HonestMachine, hostile.Apps: "{}"},
		Progress:    created,
		WritesLog:   writesLog,
	}))
	admin.waitForMachine("web", true)
	admin.createdApp("blog/web")
	return s, admin
}

func TestFollowerThatIsTooSlowLearnsWhy(t *testing.T) { //nolint:tparallel // the server gives up on every caller at the same time
	t.Parallel()
	s, admin := machineThatNeverStopsWriting(t)
	conn := s.visit("GET " + followPath + " HTTP/1.1\r\nHost: nori\r\nAuthorization: Bearer " + s.token() + "\r\n\r\n")
	http2 := newTool(t, s).follow("HTTP/2", "Bearer "+s.token())
	command := admin.command(t.Context(), "app", "logs", "blog/web", "--follow", "--lines", "0")
	printed, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var said output
	command.Stderr = &said
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { kill(command) })

	// The callers read nothing until the server is about to hang up on them.
	time.Sleep((slowLimit + answerLimit) / 2)
	for protocol, answer := range map[string]io.ReadCloser{"HTTP/1.1": conn, "HTTP/2": http2.Body} { //nolint:paralleltest // the server gives up on them at the same time
		t.Run("over "+protocol, func(t *testing.T) {
			last := lastRecord(t, answer)
			if last.End == nil || last.End.Code != "too-slow" {
				t.Errorf("the last record is %+v, want the end, because the caller is too slow", last)
			}
		})
	}
	t.Run("in the command", func(t *testing.T) {
		giveUp := time.AfterFunc(patience, func() { kill(command) }) // as in lastRecord
		defer giveUp.Stop()
		if _, err := io.Copy(io.Discard, printed); err != nil {
			t.Fatal(err)
		}
		if err := command.Wait(); err == nil {
			t.Error("app logs succeeded")
		}
		if want := "the lines of the log were not read for too long"; !strings.Contains(said.String(), want) {
			t.Errorf("app logs said %q, want it to say %q", said.String(), want)
		}
	})
	waitUntil(t, "the log of the server says it", func() bool {
		return strings.Contains(s.stderr.String(), "stopped sending a log to a caller that does not read it")
	})
}

// lastRecord reads what the server sends until it ends, and returns the last record. It
// gives up after a while: a caller that reads again before the server hangs up is not
// too slow anymore, and the log never ends.
func lastRecord(t *testing.T, answer io.ReadCloser) logRecord {
	t.Helper()
	giveUp := time.AfterFunc(patience, func() { answer.Close() })
	defer giveUp.Stop()
	last := ""
	lines := bufio.NewScanner(answer)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		if text := lines.Text(); strings.HasPrefix(text, "{") {
			last = text
			if strings.HasPrefix(text, `{"end"`) {
				break
			}
		}
	}
	return parseRecord(t, last)
}

func TestServerHangsUpOnAFollowerThatReadsNothing(t *testing.T) {
	t.Parallel()
	s, admin := machineThatNeverStopsWriting(t)
	side := s.sideOf(s.visit("GET " + followPath + " HTTP/1.1\r\nHost: nori\r\nAuthorization: Bearer " + s.token() + "\r\n\r\n"))
	command := admin.command(context.Background(), "app", "logs", "blog/web", "--follow", "--lines", "0", "--json")
	printed, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var said output
	command.Stderr = &said
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { kill(command) })

	// Before the server closes, TLS tries for 5 more seconds to say so. Although nobody
	// reads, the kernel can also make room for a few more lines, later than at first, and
	// then the limit begins again.
	waitAtMost(t, slowLimit+answerLimit+patience, "the server hangs up", func() bool { return !s.files()[side] })
	// The command learns it only once someone reads what it printed.
	if _, err := io.Copy(io.Discard, printed); err != nil {
		t.Fatal(err)
	}
	if err := command.Wait(); err == nil {
		t.Error("app logs succeeded")
	}
	failed := parseFailure(t, said.String())
	if want := "too-slow"; failed.Code != want {
		t.Errorf("the code is %q, want %q", failed.Code, want)
	}
	if want := "nothing read the output of this command for "; !strings.Contains(failed.Error, want) {
		t.Errorf("app logs said %q, want it to say %q", failed.Error, want)
	}
}

// maxFollowers is how many logs a server follows at the same time.
const maxFollowers = 10

func TestServerFollowsALimitedNumberOfLogs(t *testing.T) {
	t.Parallel()
	s, admin := machineThatNeverStopsWriting(t)
	tool := newTool(t, s)
	tool.http.Transport = newHTTP2Transport()
	tool.http.Timeout = 0
	t.Cleanup(tool.http.CloseIdleConnections)
	var followed []*http.Response
	for range maxFollowers {
		response := tool.call(http.MethodGet, followPath, "Bearer "+s.token())
		if response.StatusCode != http.StatusOK {
			t.Fatalf("after %d logs, the server answered %s", len(followed), response.Status)
		}
		followed = append(followed, response)
	}

	refused := admin.nori("", "app", "logs", "blog/web", "--follow", "--lines", "0", "--json")
	if got, want := parseFailure(t, refused.stderr).Code, "too-many-followers"; got != want {
		t.Errorf("for one more, the code is %q, want %q", got, want)
	}
	if r := admin.nori("", "app", "show", "blog/web"); r.exitCode != 0 {
		t.Errorf("app show exited with %d meanwhile: %s", r.exitCode, r.stderr)
	}
	followed[0].Body.Close()
	waitUntil(t, "the server follows another one", func() bool {
		response := tool.call(http.MethodGet, followPath, "Bearer "+s.token())
		return response.StatusCode == http.StatusOK
	})
}
