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
	Certificate []byte            `json:"certificate"`
}

// ErrNotJoined means that a machine has no server yet.
var ErrNotJoined = errors.New("this machine has not joined a server: use the command that nori machine add prints")

// loadMembership returns what a file keeps, or ErrNotJoined if there is no file.
func loadMembership(path string) (membership, error) {
	content, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return membership{}, ErrNotJoined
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

func (m membership) save(file *private.File) error {
	content, err := json.Marshal(m)
	if err != nil {
		return errors.Join(err, file.Discard())
	}
	return file.Replace(content)
}
