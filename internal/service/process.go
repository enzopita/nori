package service

import (
	"fmt"
	"io"
	"net"
	"os"
	"syscall"
)

// SayReady tells systemd that the service does its work from now on. It does
// nothing in a command that is not a service.
func SayReady() error {
	path := os.Getenv("NOTIFY_SOCKET")
	if path == "" {
		return nil
	}
	conn, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		return err
	}
	defer conn.Close()
	_, err = conn.Write([]byte("READY=1"))
	return err
}

// InJournal reports whether what is written to an output goes to the journal of
// the system, which keeps it and shows it to others.
func InJournal(output io.Writer) bool {
	file, ok := output.(*os.File)
	if !ok {
		return false
	}
	var stat syscall.Stat_t
	if err := syscall.Fstat(int(file.Fd()), &stat); err != nil {
		return false
	}
	return os.Getenv("JOURNAL_STREAM") == fmt.Sprintf("%d:%d", stat.Dev, stat.Ino)
}
