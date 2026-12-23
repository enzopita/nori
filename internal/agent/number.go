package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/enzopita/nori/internal/private"
	"github.com/enzopita/nori/internal/trust"
)

const (
	lastConnectionName = "last-connection.json"
	lastRefusalName    = "last-refusal.json"
)

// lastConnection is what the agent keeps of the last time that the server
// accepted it. It has a file of its own, because the one of the membership has
// the key of the machine, and is not written again.
type lastConnection struct {
	// Certificate is of the membership that connected. A machine that joins again
	// has another one, and starts without a number.
	Certificate trust.Fingerprint `json:"certificate"`
	Number      int64             `json:"number"`
}

func (m membership) lastConnectionPath() string {
	return filepath.Join(filepath.Dir(m.path), lastConnectionName)
}

func (m membership) lastRefusalPath() string {
	return filepath.Join(filepath.Dir(m.path), lastRefusalName)
}

func (m membership) fingerprint() trust.Fingerprint {
	return trust.AgentKey{Private: m.Key, Certificate: m.Certificate}.Fingerprint()
}

// number returns the number that the server gave on the last connection, or 0
// before the first one.
func (m membership) number() (int64, error) {
	path := m.lastConnectionPath()
	content, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var last lastConnection
	if err := json.Unmarshal(content, &last); err != nil {
		return 0, fmt.Errorf("read %s: %w. Delete it, and an administrator can let this agent in: nori machine accept %s", path, err, m.Name)
	}
	if last.Certificate != m.fingerprint() {
		return 0, nil
	}
	return last.Number, nil
}

// keepNumber keeps the number that the server gave on this connection.
func (m membership) keepNumber(number int64) error {
	return m.keepConnection(m.lastConnectionPath(), number)
}

// keepRefusal keeps that the server refused the agent with the number that it has. Once the
// server accepts it, it has another one, and the refusal says nothing anymore. The file is
// not the one of the number, because another agent with this folder can be keeping that.
func (m membership) keepRefusal() error {
	number, err := m.number()
	if err != nil {
		return err
	}
	return m.keepConnection(m.lastRefusalPath(), number)
}

func (m membership) keepConnection(path string, number int64) error {
	content, err := json.Marshal(lastConnection{Certificate: m.fingerprint(), Number: number})
	if err != nil {
		return err
	}
	file, err := private.Create(path)
	if err != nil {
		return err
	}
	return file.Replace(content)
}

// wasRefused reports whether the server refused the agent since it last accepted it, as
// far as the agent can tell: one that cannot find out counts as refused.
func (m membership) wasRefused() bool {
	content, err := os.ReadFile(m.lastRefusalPath())
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	var refused lastConnection
	if err == nil {
		err = json.Unmarshal(content, &refused)
	}
	number, errNumber := m.number()
	if err := errors.Join(err, errNumber); err != nil {
		slog.Error("could not find out whether the server refused this agent, so it does nothing without the server", "file", m.lastRefusalPath(), "error", err)
		return true
	}
	return refused == lastConnection{Certificate: m.fingerprint(), Number: number}
}
