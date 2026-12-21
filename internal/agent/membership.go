package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/enzopita/nori/internal/private"
	"github.com/enzopita/nori/internal/trust"
)

const membershipName = "agent.json"

// membership is what a machine keeps of the server that it joined. It holds the
// private key of the machine, so only the current user can read its file.
type membership struct {
	Server      string            `json:"server"` // address, as host:port
	Fingerprint trust.Fingerprint `json:"fingerprint"`
	Name        string            `json:"name"` // name of the machine
	Key         []byte            `json:"key"`
	Certificate []byte            `json:"certificate,omitempty"`
}

// joined reports whether the server accepted the machine.
func (m membership) joined() bool { return len(m.Certificate) > 0 }

func (m membership) key() trust.AgentKey {
	return trust.AgentKey{Private: m.Key, Certificate: m.Certificate}
}

// loadMembership returns what a file keeps, or an empty membership if there is
// no file.
func loadMembership(path string) (membership, error) {
	content, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return membership{}, nil
	}
	if err != nil {
		return membership{}, err
	}
	var m membership
	if err := json.Unmarshal(content, &m); err != nil {
		return membership{}, fmt.Errorf("read %s: %w", path, err)
	}
	return m, nil
}

func (m membership) save(path string) error {
	content, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return private.WriteFile(path, content)
}
