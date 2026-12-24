package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/crypto/ssh"
)

// patience is for what a machine with one processor takes its time to do, such
// as installing packages or starting again.
const patience = 3 * time.Minute

// machine is a virtual machine that this run created.
type machine struct {
	system     string // a key of images
	name       string // what Multipass calls it
	private    string // its address in the private network, which never changes
	files      string // where the files of the run are
	connection *ssh.Client
	isOff      bool // whether a test turned it off
}

// connect waits until the machine lets this run sign in. Its address can change
// each time it starts.
func (m *machine) connect(ctx context.Context) error {
	key, err := os.ReadFile(filepath.Join(m.files, keyFile))
	if err != nil {
		return err
	}
	signer, err := ssh.ParsePrivateKey(key)
	if err != nil {
		return err
	}
	hostKey, err := os.ReadFile(filepath.Join(m.files, hostFile))
	if err != nil {
		return err
	}
	host, err := ssh.ParsePrivateKey(hostKey)
	if err != nil {
		return err
	}
	config := &ssh.ClientConfig{
		User: "ubuntu", // Multipass gives this user to every system
		Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)},
		// The machine got this key from the run. It can have others, of its own.
		HostKeyCallback:   ssh.FixedHostKey(host.PublicKey()),
		HostKeyAlgorithms: []string{host.PublicKey().Type()},
		Timeout:           5 * time.Second,
	}
	for {
		address, err := m.address(ctx)
		if err == nil {
			m.connection, err = m.dial(ctx, net.JoinHostPort(address, "22"), config)
		}
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("cannot sign in: %w", err)
		case <-time.After(time.Second):
		}
	}
}

// dial connects to an address of the machine.
func (m *machine) dial(ctx context.Context, address string, config *ssh.ClientConfig) (*ssh.Client, error) {
	if !onWSL() {
		return ssh.Dial("tcp", address, config)
	}
	relay, err := startRelay(ctx, filepath.Join(m.files, relayFile), address)
	if err != nil {
		return nil, err
	}
	conn, channels, requests, err := ssh.NewClientConn(relay, address, config)
	if err != nil {
		relay.Close()
		return nil, err
	}
	return ssh.NewClient(conn, channels, requests), nil
}

// address returns the address that the other machines reach this one at.
func (m *machine) address(ctx context.Context) (string, error) {
	output, err := multipass(ctx, "info", "--format", "json", m.name).Output()
	if err != nil {
		return "", fmt.Errorf("multipass info: %w", err)
	}
	var answer struct {
		Info map[string]struct {
			IPv4 []string `json:"ipv4"`
		} `json:"info"`
	}
	if err := json.Unmarshal(output, &answer); err != nil {
		return "", fmt.Errorf("multipass info: %w", err)
	}
	addresses := answer.Info[m.name].IPv4
	if len(addresses) == 0 {
		return "", errors.New("it has no address yet")
	}
	return addresses[0], nil // the ones of container networks follow
}

type result struct {
	stdout, stderr string
	exitCode       int
}

// execute runs a command to its end, as a user who can use sudo. With a
// terminal, it types the answer there instead.
func (m *machine) execute(ctx context.Context, command string, stdin, terminal io.Reader) (result, error) {
	var stdout, stderr bytes.Buffer
	exitCode, err := m.executeTo(ctx, command, stdin, terminal, &stdout, &stderr)
	if err != nil {
		return result{}, fmt.Errorf("%w\n%s%s", err, stdout.String(), stderr.String())
	}
	return result{stdout.String(), stderr.String(), exitCode}, nil
}

// executeTo does what execute does, writes what the command prints as it comes,
// and returns the exit code.
func (m *machine) executeTo(
	ctx context.Context, command string, stdin, terminal io.Reader, stdout, stderr io.Writer,
) (int, error) {
	session, err := m.connection.NewSession()
	if err != nil {
		return 0, err
	}
	defer session.Close()
	session.Stdin, session.Stdout, session.Stderr = stdin, stdout, stderr
	if terminal != nil {
		session.Stdin = terminal
		if err := session.RequestPty("xterm", 40, 200, nil); err != nil {
			return 0, err
		}
	}
	defer context.AfterFunc(ctx, func() { session.Close() })()

	err = session.Run(command)
	var exit *ssh.ExitError
	if err != nil && !errors.As(err, &exit) || ctx.Err() != nil {
		return 0, fmt.Errorf("%s: %w", command, errors.Join(err, ctx.Err()))
	}
	if exit != nil {
		return exit.ExitStatus(), nil
	}
	return 0, nil
}

// copyFile copies a file of this computer to the machine. The command there
// reads it from its input.
func (m *machine) copyFile(ctx context.Context, source, command string) error {
	content, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	r, err := m.execute(ctx, command, bytes.NewReader(content), nil)
	if err != nil {
		return fmt.Errorf("cannot copy %s: %w", source, err)
	}
	if r.exitCode != 0 {
		return fmt.Errorf("cannot copy %s: %s exited with %d: %s", source, command, r.exitCode, r.stderr)
	}
	return nil
}
