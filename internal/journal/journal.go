// Package journal is the only one that knows the journal of systemd. It reads what
// the user who runs nori can read of its own part of it.
package journal

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// Entry is an entry of the journal, with the fields that the query asks for.
type Entry struct {
	Cursor string // tells where the entry is
	At     time.Time
	Fields map[string][]byte
}

// Query says which entries to read.
type Query struct {
	// Matches are fields with their values, such as MESSAGE=hello. An entry has all of
	// the fields. Of those with the same name, it has one.
	Matches []string
	Fields  []string // names of the ones to read
}

// maxField is how many bytes of a field Nori reads. An entry with more has nothing
// for Nori, which has to stay small, so the field is missing in it.
const maxField = 64 << 10

// Before reads the entries of a query that come before a cursor, or all of them if it
// is empty, the newest first. It gives them to each one by one, until that returns
// false.
func Before(ctx context.Context, query Query, cursor string, each func(Entry) bool) error {
	options := []string{"--reverse"}
	if cursor != "" {
		options = append(options, "--after-cursor="+cursor) // in the direction of reading
	}
	err := read(ctx, query, options, func(entry Entry) error {
		if !each(entry) {
			return errStopped
		}
		return nil
	}, func() error { return nil })
	if errors.Is(err, errStopped) {
		return nil
	}
	return err
}

// errStopped is how a reader says that it needs no more.
var errStopped = errors.New("stopped reading")

// After reads the entries of a query that come after a cursor, the oldest first, and
// goes on with the new ones until ctx is done. It gives them to each one by one, and
// calls pause whenever no other one is here yet. If one of them fails, it stops and
// returns that error. While they take their time, the entries stay in the journal.
func After(ctx context.Context, query Query, cursor string, each func(Entry) error, pause func() error) error {
	if err := read(ctx, query, []string{"--follow", "--no-tail", "--after-cursor=" + cursor}, each, pause); err != nil {
		return err
	}
	return errors.New("journalctl stopped following the journal")
}

// read runs journalctl, and gives what it prints to each and pause, as After does. It
// ends with journalctl.
func read(ctx context.Context, query Query, options []string, each func(Entry) error, pause func() error) error {
	ctx, stop := context.WithCancel(ctx) // journalctl changes nothing, so it can be killed at any moment
	defer stop()
	args := append([]string{"--user", "--quiet", "--no-pager", "--output=export", "--output-fields=" + strings.Join(query.Fields, ",")}, options...)
	command := exec.CommandContext(ctx, "journalctl", append(args, query.Matches...)...) //nolint:gosec // G204: only Nori chooses the arguments
	command.WaitDelay = time.Second
	var complaint bytes.Buffer
	command.Stderr = &complaint
	output, err := command.StdoutPipe()
	if err != nil {
		return err
	}
	if err := command.Start(); err != nil {
		return err
	}
	if err := readEntries(bufio.NewReader(output), each, pause); err != nil {
		stop()
		_ = command.Wait() //nolint:errcheck // it was killed
		return err
	}
	err = command.Wait()
	switch {
	case err != nil && ctx.Err() != nil:
		return context.Cause(ctx)
	case err != nil && !errors.Is(err, exec.ErrWaitDelay): // it ended well then, and all that it printed was read
		return fmt.Errorf("journalctl: %w: %s", err, bytes.TrimSpace(complaint.Bytes()))
	}
	return nil
}

// readEntries reads the Journal Export Format, which keeps every byte of a field.
func readEntries(r *bufio.Reader, each func(Entry) error, pause func() error) error {
	entry := Entry{Fields: map[string][]byte{}}
	for {
		name, value, err := readField(r)
		if errors.Is(err, io.EOF) {
			return nil // an entry that did not end is not one
		}
		if err != nil {
			return err
		}
		switch name {
		case "": // the entry ends
			if entry.Cursor == "" {
				continue
			}
			if err := each(entry); err != nil {
				return err
			}
			if r.Buffered() == 0 {
				if err := pause(); err != nil {
					return err
				}
			}
			entry = Entry{Fields: map[string][]byte{}}
		case "__CURSOR":
			entry.Cursor = string(value)
		case "__REALTIME_TIMESTAMP":
			microseconds, err := strconv.ParseInt(string(value), 10, 64)
			if err != nil {
				return fmt.Errorf("an entry of the journal has no time: %w", err)
			}
			entry.At = time.UnixMicro(microseconds).UTC()
		default:
			if value != nil {
				entry.Fields[name] = value
			}
		}
	}
}

// readField reads a field, or the empty line after the last one of an entry. The
// value is nil if it is too long.
func readField(r *bufio.Reader) (name string, value []byte, err error) {
	line, long, err := readLine(r)
	if err != nil {
		return "", nil, err
	}
	before, after, simple := bytes.Cut(line, []byte("="))
	switch {
	case len(line) == 0:
		return "", nil, nil
	case simple && long:
		return string(before), nil, nil
	case simple:
		return string(before), after, nil
	}
	// The value can have any byte: its length comes first, and the end of a line after it.
	var length uint64
	if err := binary.Read(r, binary.LittleEndian, &length); err != nil {
		return "", nil, err
	}
	if length > maxField {
		_, err := io.CopyN(io.Discard, r, int64(min(length, 1<<62))+1)
		return string(line), nil, err
	}
	value = make([]byte, length+1)
	if _, err := io.ReadFull(r, value); err != nil {
		return "", nil, err
	}
	return string(line), value[:length], nil
}

// readLine reads a line without its end. If it is long, it has only its beginning.
func readLine(r *bufio.Reader) (line []byte, long bool, err error) {
	for {
		part, err := r.ReadSlice('\n')
		if len(line)+len(part) <= maxField {
			line = append(line, part...)
		} else {
			long = true
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return bytes.TrimSuffix(line, []byte("\n")), long, err
	}
}

// ErrUnreadable means that the user cannot read what it writes in the journal. That is
// the case on a machine that keeps its journal only in memory, where it belongs to
// root.
var ErrUnreadable = errors.New("the user cannot read what it writes in the journal")

// Check writes a line in the journal and reads it back. It returns where the line is,
// or ErrUnreadable if it does not find the line until ctx is done. Nothing else tells
// a journal that the user cannot read from one that has nothing to read.
func Check(ctx context.Context) (cursor string, err error) {
	line := "nori checks that it can read what it writes here: " + rand.Text()
	write := exec.CommandContext(ctx, "systemd-cat", "--identifier=nori")
	write.Stdin = strings.NewReader(line + "\n")
	if output, err := write.CombinedOutput(); err != nil {
		return "", fmt.Errorf("systemd-cat: %w: %s", err, bytes.TrimSpace(output))
	}
	for {
		err := Before(ctx, Query{Matches: []string{"MESSAGE=" + line}, Fields: []string{"MESSAGE"}}, "", func(entry Entry) bool {
			cursor = entry.Cursor
			return false
		})
		if err == nil && cursor != "" {
			return cursor, nil
		}
		// journalctl also fails if the user can read no part of the journal.
		if errors.Is(err, exec.ErrNotFound) {
			return "", err
		}
		select {
		case <-ctx.Done():
			return "", errors.Join(ErrUnreadable, err)
		case <-time.After(checkInterval):
		}
	}
}

// checkInterval is how long Check waits before it looks again.
const checkInterval = 100 * time.Millisecond
