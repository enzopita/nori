package test

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// The programs that reach the journal of systemd. Every computer of a test finds
// stand-ins first, as with systemctl. The tests with the real Podman use the real
// ones.
const (
	journalctlName = "journalctl"
	systemdCatName = "systemd-cat"
)

// journalEntry is what the stand-in for the journal keeps of an entry.
type journalEntry struct {
	At     int64             `json:"at"` // microseconds since 1970
	Fields map[string][]byte `json:"fields"`
}

// entries is the file where the stand-in keeps the journal of the apps of a user,
// one entry in each line.
func (s systemd) entries() string { return s.state("entries") }

// journalLost is a file that exists while the user cannot read the journal.
func (s systemd) journalLost() string { return s.state("journal-lost") }

// journalHeld is a file that exists while something keeps the errors of journalctl open for a
// while after it ended.
func (s systemd) journalHeld() string { return s.state("journal-held") }

func (s systemd) addToJournal(entries ...journalEntry) error {
	if err := os.MkdirAll(filepath.Dir(s.entries()), 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(s.entries(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	var lines []byte
	for _, entry := range entries {
		line, err := json.Marshal(entry)
		if err != nil {
			return err
		}
		lines = append(append(lines, line...), '\n')
	}
	_, err = file.Write(lines)
	return err
}

// readJournal returns the entries that begin at a place of the file, and the place
// where the next ones will.
func (s systemd) readJournal(from int64) (entries []journalEntry, next int64, err error) {
	if _, err := os.Stat(s.journalLost()); err == nil {
		return nil, from, nil
	}
	file, err := os.Open(s.entries())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, from, nil
	}
	if err != nil {
		return nil, 0, err
	}
	defer file.Close()
	content, err := io.ReadAll(io.NewSectionReader(file, from, math.MaxInt64-from))
	if err != nil {
		return nil, 0, err
	}
	content = content[:bytes.LastIndexByte(content, '\n')+1] // the rest is still being written
	for line := range strings.Lines(string(content)) {
		var entry journalEntry
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			return nil, 0, err
		}
		entries = append(entries, entry)
	}
	return entries, from + int64(len(content)), nil
}

// standInForSystemdCat writes each line of its input to the journal.
func standInForSystemdCat() int {
	s := systemd{home: os.Getenv("HOME")}
	content, err := io.ReadAll(os.Stdin)
	if err == nil {
		for line := range strings.Lines(string(content)) {
			err = errors.Join(err, s.addToJournal(journalEntry{
				At: time.Now().UnixMicro(), Fields: map[string][]byte{"MESSAGE": []byte(strings.TrimSuffix(line, "\n"))},
			}))
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// standInForJournalctl answers the options that nori uses, as journalctl does, and
// returns its exit code.
func standInForJournalctl(args []string) int {
	asked := journalQuery{systemd: systemd{home: os.Getenv("HOME")}, matches: map[string][]string{}}
	err := asked.parse(args)
	if _, notHeld := os.Stat(asked.systemd.journalHeld()); err == nil && notHeld == nil {
		holder := exec.Command("/bin/sleep", "3")
		holder.Stderr = os.Stderr
		err = holder.Start()
	}
	if err == nil {
		err = asked.answer()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// journalQuery is what the arguments of journalctl ask for.
type journalQuery struct {
	systemd         systemd
	reverse, follow bool
	after           int // number of the entry that the cursor has, or 0
	matches         map[string][]string
}

func (q *journalQuery) parse(args []string) error {
	for _, arg := range args {
		name, value, _ := strings.Cut(arg, "=")
		var err error
		switch {
		case !strings.HasPrefix(name, "--"):
			q.matches[name] = append(q.matches[name], value)
		case name == "--user", name == "--quiet", name == "--no-pager", name == "--no-tail", name == "--output-fields", arg == "--output=export":
		case name == "--reverse":
			q.reverse = true
		case name == "--follow":
			q.follow = true
		case name == "--after-cursor":
			q.after, err = numberOf(value)
		default:
			err = fmt.Errorf("the stand-in for journalctl does not know %s", arg)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// cursorOf returns the cursor of the entry with a number, from 1 on, in the format
// of the real ones.
func cursorOf(number int) string {
	const id = "0123456789abcdef0123456789abcdef"
	return fmt.Sprintf("s=%s;i=%x;b=%[1]s;m=1;t=1;x=1", id, number)
}

func numberOf(cursor string) (int, error) {
	for number := 1; number < 1_000_000; number++ {
		if cursorOf(number) == cursor {
			return number, nil
		}
	}
	return 0, errors.New("Failed to seek to cursor: Invalid argument")
}

func (q *journalQuery) answer() error {
	entries, next, err := q.systemd.readJournal(0)
	if err != nil {
		return err
	}
	var numbers []int
	for i, entry := range entries {
		number := i + 1
		if q.after != 0 && (q.reverse && number >= q.after || !q.reverse && number <= q.after) {
			continue
		}
		if q.asksFor(entry) {
			numbers = append(numbers, number)
		}
	}
	if q.reverse {
		slices.Reverse(numbers)
	}
	out := bufio.NewWriter(os.Stdout)
	for _, number := range numbers {
		export(out, number, entries[number-1])
	}
	if err := out.Flush(); err != nil {
		return err
	}
	if !q.follow {
		return nil
	}
	if err := os.WriteFile(q.systemd.follower(os.Getpid()), nil, 0o600); err != nil {
		return err
	}
	reader := []unix.PollFd{{Fd: int32(os.Stdout.Fd())}}
	for seen := len(entries); ; {
		var added []journalEntry
		if added, next, err = q.systemd.readJournal(next); err != nil {
			return err
		}
		for _, entry := range added {
			seen++
			if q.asksFor(entry) {
				export(out, seen, entry)
			}
		}
		if err := out.Flush(); err != nil {
			return err
		}
		// The real one also ends when nobody can read what it prints anymore.
		if gone, err := unix.Poll(reader, 10); gone > 0 || err != nil && !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

// follower is a file that says that a process follows the journal, or did.
func (s systemd) follower(pid int) string { return s.state(fmt.Sprint("follower-", pid)) }

// followers returns how many processes follow the journal of the computer.
func (c *computer) followers() int {
	c.t.Helper()
	files, err := filepath.Glob(c.systemd().state("follower-*"))
	if err != nil {
		c.t.Fatal(err)
	}
	follow := 0
	for _, file := range files {
		pid, err := strconv.Atoi(strings.TrimPrefix(filepath.Base(file), "follower-"))
		if err != nil {
			c.t.Fatal(err)
		}
		if syscall.Kill(pid, 0) == nil {
			follow++
		}
	}
	return follow
}

// asksFor reports whether an entry has what the matches say: one of the values of
// each field.
func (q *journalQuery) asksFor(entry journalEntry) bool {
	for field, values := range q.matches {
		value, found := entry.Fields[field]
		if !found || !slices.Contains(values, string(value)) {
			return false
		}
	}
	return true
}

// export writes an entry in the Journal Export Format.
func export(w *bufio.Writer, number int, entry journalEntry) {
	fmt.Fprintf(w, "__CURSOR=%s\n__REALTIME_TIMESTAMP=%d\n", cursorOf(number), entry.At)
	for field, value := range entry.Fields {
		if !slices.ContainsFunc(value, func(b byte) bool { return b < ' ' && b != '\t' || b >= 0x7f }) {
			fmt.Fprintf(w, "%s=%s\n", field, value)
			continue
		}
		fmt.Fprintf(w, "%s\n", field)
		binary.Write(w, binary.LittleEndian, uint64(len(value))) //nolint:errcheck // Flush says whether it failed
		fmt.Fprintf(w, "%s\n", value)
	}
	fmt.Fprintln(w)
}

// written is what an app writes at once.
type written struct {
	text       string
	stderr     bool
	unfinished bool          // whether the line goes on in what comes next
	container  string        // or empty for the only one that the app had
	operation  string        // or empty for the one that wrote the unit of the app
	age        time.Duration // how long ago the app wrote it
}

// appWrites makes the app with an ID write to its log, as conmon sends it to the
// journal: with what the unit of the app asks for.
func (c *computer) appWrites(id string, all ...written) {
	c.t.Helper()
	name := appPrefix + id
	unit, err := c.systemd().loadedUnit(name)
	if err != nil {
		c.t.Fatal(err)
	}
	var tag string
	toJournal := false
	for line := range strings.Lines(string(unit)) {
		if value, found := strings.CutPrefix(strings.TrimSpace(line), "LogOpt=tag="); found {
			tag = value
		}
		toJournal = toJournal || strings.TrimSpace(line) == "LogDriver=journald"
	}
	if !toJournal {
		c.t.Fatalf("the log of the app does not go to the journal:\n%s", unit)
	}
	if tag == "" {
		c.t.Fatalf("the log of the app has no mark:\n%s", unit)
	}
	var entries []journalEntry
	for _, w := range all {
		fields := map[string][]byte{
			"MESSAGE": []byte(w.text + "\n"), "PRIORITY": []byte("6"),
			"CONTAINER_NAME": []byte(name), "CONTAINER_TAG": []byte(tag), "CONTAINER_ID": []byte("0123456789ab"),
		}
		if w.stderr {
			fields["PRIORITY"] = []byte("3")
		}
		if w.unfinished {
			fields["MESSAGE"], fields["CONTAINER_PARTIAL_MESSAGE"] = []byte(w.text), []byte("true")
		}
		if w.container != "" {
			fields["CONTAINER_ID"] = []byte(w.container)
		}
		if w.operation != "" {
			fields["CONTAINER_TAG"] = []byte(w.operation)
		}
		entries = append(entries, journalEntry{At: time.Now().Add(-w.age).UnixMicro(), Fields: fields})
	}
	if err := c.systemd().addToJournal(entries...); err != nil {
		c.t.Fatal(err)
	}
}
