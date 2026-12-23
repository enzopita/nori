package main

import (
	"context"
	"io"
	"net"
	"os/exec"
	"sync"
	"time"
)

// onWSL reports whether Multipass is the one of the Windows around this Linux.
// Programs of Windows run from here, but the network of the machines is out of
// reach, except for them.
var onWSL = sync.OnceValue(func() bool {
	if _, err := exec.LookPath("multipass"); err == nil {
		return false
	}
	_, err := exec.LookPath("multipass.exe")
	return err == nil
})

// multipass returns a command of Multipass.
func multipass(ctx context.Context, args ...string) *exec.Cmd {
	program := "multipass"
	if onWSL() {
		program = "multipass.exe"
	}
	return exec.CommandContext(ctx, program, args...)
}

// buildRelay builds the program that reaches the machines for startRelay.
func buildRelay(ctx context.Context, path string) error {
	return build(ctx, "windows", "build", "-o", path, "github.com/enzopita/nori/test/machines/relay")
}

// relay is a connection through a program of Windows. It has no deadlines, and
// ends with the program.
type relay struct {
	io.Reader
	io.WriteCloser
	program *exec.Cmd
}

// startRelay connects to an address that only Windows reaches.
func startRelay(ctx context.Context, path, address string) (*relay, error) {
	// The connection outlives ctx, which is only for creating it.
	program := exec.CommandContext(context.WithoutCancel(ctx), path, address)
	stdin, err := program.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := program.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := program.Start(); err != nil {
		return nil, err
	}
	return &relay{stdout, stdin, program}, nil
}

// Close ends the program, which ends when nothing more can come from here.
func (r *relay) Close() error {
	err := r.WriteCloser.Close()
	r.program.Wait() //nolint:errcheck // how it ended says nothing about the connection
	return err
}

func (*relay) LocalAddr() net.Addr              { return &net.TCPAddr{} }
func (*relay) RemoteAddr() net.Addr             { return &net.TCPAddr{} }
func (*relay) SetDeadline(time.Time) error      { return nil }
func (*relay) SetReadDeadline(time.Time) error  { return nil }
func (*relay) SetWriteDeadline(time.Time) error { return nil }
