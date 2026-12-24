package link_test

import (
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strings"
	"testing"

	"github.com/enzopita/nori/internal/link"
)

// endsSaying is a machine that waits for the first request and ends the connection, with a
// reason of its own. HTTP/2 lets it say anything there.
func endsSaying(conn net.Conn, why string) error {
	const headers, settings, goAway = 1, 4, 7
	frame := func(kind byte, content []byte) error {
		header := binary.BigEndian.AppendUint32(nil, uint32(len(content))<<8|uint32(kind))
		_, err := conn.Write(append(append(header, 0, 0, 0, 0, 0), content...)) // no flags, and about the whole connection
		return err
	}
	const preface = "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"
	if _, err := io.CopyN(io.Discard, conn, int64(len(preface))); err != nil {
		return err
	}
	for asked := false; !asked; {
		header := make([]byte, 9)
		if _, err := io.ReadFull(conn, header); err != nil {
			return err
		}
		if _, err := io.CopyN(io.Discard, conn, int64(binary.BigEndian.Uint32(header)>>8)); err != nil {
			return err
		}
		asked = header[3] == headers
	}
	go io.Copy(io.Discard, conn) //nolint:errcheck // it ends with the connection
	const lastStream, noError = "\x7f\xff\xff\xff", "\x00\x00\x00\x00"
	return errors.Join(frame(settings, nil), frame(goAway, []byte(lastStream+noError+why)), conn.Close())
}

// Someone else can control a machine, and the server writes these errors to its log.
func TestMachineCannotSayMuchWhenItEndsTheConnection(t *testing.T) {
	t.Parallel()
	server, machine := net.Pipe()
	ended := make(chan error, 1)
	go func() { ended <- endsSaying(machine, strings.Repeat("full ", 3000)) }()
	agent, err := link.Open(t.Context(), server)
	if err != nil {
		t.Fatal(err)
	}
	defer agent.Close()

	_, err = agent.Describe(t.Context())
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
	if err == nil {
		t.Fatal("the machine described itself")
	}
	if !strings.Contains(err.Error(), "full full") {
		t.Fatalf("the error does not have what the machine said, so this shows nothing: %v", err)
	}
	if got := len(err.Error()); got > 1100 {
		t.Errorf("the error has %d characters, want at most 1100", got)
	}
}
