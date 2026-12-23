package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/enzopita/nori/internal/private"
	"github.com/enzopita/nori/internal/trust"
)

const lastConnectionName = "last-connection.json"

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
	content, err := json.Marshal(lastConnection{Certificate: m.fingerprint(), Number: number})
	if err != nil {
		return err
	}
	file, err := private.Create(m.lastConnectionPath())
	if err != nil {
		return err
	}
	return file.Replace(content)
}
