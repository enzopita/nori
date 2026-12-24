package test

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/enzopita/nori/test/hostile"
)

const followPath = "/api/v1/projects/blog/apps/web/logs/follow"

// slowLimit is how long a caller that follows a log can stop reading. The server hangs
// up on one that still does not read after answerLimit, as with any other answer.
const slowLimit = 20 * time.Second

// givesUpOnAFollower is in the log of a server that hangs up on such a caller.
const givesUpOnAFollower = "stopped sending a log to a caller that does not read it"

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
			if record := parseRecord(t, text); record.Line == nil {
				t.Fatalf("over %s, the server sent %s, want a line", protocol, text)
			} else if record.Line.Text != want {
				t.Errorf("over %s, the server sent the line %q, want %q", protocol, record.Line.Text, want)
			}
		}
	}
}

// endlessLog is what an app writes that never stops, as fast as the server takes it.
type endlessLog struct {
	line      string
	followers atomic.Int32
	taken     atomic.Int64 // when the server last took a line, in nanoseconds
}

func (l *endlessLog) write(server io.Writer) {
	l.taken.Store(time.Now().UnixNano())
	l.followers.Add(1)
	for {
		if _, err := io.WriteString(server, l.line); err != nil {
			return
		}
		l.taken.Store(time.Now().UnixNano())
	}
}

// waits returns for how long the server took nothing, because every caller makes it wait.
func (l *endlessLog) waits() time.Duration { return time.Since(time.Unix(0, l.taken.Load())) }

// machineThatNeverStopsWriting connects a machine whose app blog/web has an endless log.
func machineThatNeverStopsWriting(t *testing.T) (*server, *computer, *endlessLog) {
	t.Helper()
	log := &endlessLog{line: fmt.Sprintf(`{"at":"2026-01-01T00:00:00Z","stream":"stdout","text":%q,"operation":"aaaaaaaaaaaa","container":"0123456789ab"}`+"\n",
		base64.StdEncoding.EncodeToString([]byte(strings.Repeat("x", 1000))))}
	s, admin := machineThatWritesLog(t, log.write)
	return s, admin, log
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
	s, admin, log := machineThatNeverStopsWriting(t)
	// The command takes the longest to begin, so the others wait for it.
	command := admin.followsLogsUnread()
	waitUntil(t, "the command follows the log", func() bool { return log.followers.Load() == 1 })
	conn := s.visit("GET " + followPath + " HTTP/1.1\r\nHost: nori\r\nAuthorization: Bearer " + s.token() + "\r\n\r\n")
	http2 := newTool(t, s).follow("HTTP/2", "Bearer "+s.token())
	waitUntil(t, "the others do too", func() bool { return log.followers.Load() == 3 })

	// The callers read nothing until the server is about to hang up on them.
	const slow = (slowLimit + answerLimit) / 2
	waitAtMost(t, slow+patience, "the callers were slow for long enough", func() bool { return log.waits() >= slow })
	for protocol, answer := range map[string]io.ReadCloser{"HTTP/1.1": conn, "HTTP/2": http2.Body} { //nolint:paralleltest // the server gives up on them at the same time
		t.Run("over "+protocol, func(t *testing.T) {
			last := lastRecord(t, answer)
			if last.End == nil {
				t.Fatalf("the last record is %+v, want the end", last)
			}
			if got, want := last.End.Code, "too-slow"; got != want {
				t.Errorf("the log ended with the code %q, want %q", got, want)
			}
		})
	}
	t.Run("in the command", func(t *testing.T) {
		said, err := command.readToTheEnd(t)
		if err == nil {
			t.Error("app logs succeeded")
		}
		if want := "the lines of the log were not read for too long"; !strings.Contains(said, want) {
			t.Errorf("app logs said %q, want it to say %q", said, want)
		}
	})
	// The server also hangs up on the caller that has a connection of its own.
	if err := conn.SetReadDeadline(time.Now().Add(patience)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, conn); err != nil {
		t.Errorf("after the reason, the connection goes on: %v", err)
	}
	waitUntil(t, "the log of the server says it", func() bool {
		return strings.Contains(s.stderr.String(), givesUpOnAFollower)
	})
}

// unreadCommand is a command that follows a log, and whose output nobody reads yet.
type unreadCommand struct {
	*exec.Cmd
	printed io.Reader
	said    output
}

func (c *computer) followsLogsUnread(args ...string) *unreadCommand {
	c.t.Helper()
	command := &unreadCommand{Cmd: c.command(context.Background(), append([]string{"app", "logs", "blog/web", "--follow", "--lines", "0"}, args...)...)}
	printed, err := command.StdoutPipe()
	if err != nil {
		c.t.Fatal(err)
	}
	command.printed, command.Stderr = printed, &command.said
	if err := command.Start(); err != nil {
		c.t.Fatal(err)
	}
	c.t.Cleanup(func() { kill(command.Cmd) })
	return command
}

// readToTheEnd reads what the command printed until it ends, and returns what it said and
// the error of a command that failed. It gives up after a while, as lastRecord does.
func (c *unreadCommand) readToTheEnd(t *testing.T) (string, error) {
	t.Helper()
	giveUp := time.AfterFunc(patience, func() { kill(c.Cmd) })
	defer giveUp.Stop()
	if _, err := io.Copy(io.Discard, c.printed); err != nil {
		t.Fatal(err)
	}
	err := c.Wait()
	return c.said.String(), err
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
	s, _, _ := machineThatNeverStopsWriting(t)
	side := s.sideOf(s.visit("GET " + followPath + " HTTP/1.1\r\nHost: nori\r\nAuthorization: Bearer " + s.token() + "\r\n\r\n"))

	// Before the server closes, TLS tries for 5 more seconds to say so. Although nobody
	// reads, the kernel can also make room for a few more lines, later than at first, and
	// then the limit begins again.
	waitAtMost(t, slowLimit+answerLimit+patience, "the server hangs up", func() bool { return !s.files()[side] })
}

func TestCommandSaysThatNothingReadsItsOutput(t *testing.T) {
	t.Parallel()
	s, admin, _ := machineThatNeverStopsWriting(t)
	command := admin.followsLogsUnread("--json")

	// If someone reads before the server gives up, the command is only slow, and the server
	// can still tell it so.
	waitAtMost(t, answerLimit+2*patience, "the server gives up on the command", func() bool {
		return strings.Contains(s.stderr.String(), givesUpOnAFollower)
	})
	said, err := command.readToTheEnd(t)
	if err == nil {
		t.Error("app logs succeeded")
	}
	failed := parseFailure(t, said)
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
	s, admin, _ := machineThatNeverStopsWriting(t)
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
