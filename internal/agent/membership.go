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

const membershipName = "agent.json"

func (c Config) membershipPath() string { return filepath.Join(c.Data, membershipName) }

// membership is what a machine keeps of the server that it joined. It holds the
// private key of the machine, so its file is created for the current user only.
type membership struct {
	path        string            // of the file
	Server      string            `json:"server"` // address, as host:port
	Fingerprint trust.Fingerprint `json:"fingerprint"`
	Name        string            `json:"name"` // name of the machine
	Key         []byte            `json:"key"`
	Certificate []byte            `json:"certificate"`
	// Unmanaged is what podman.Apps has with this name.
	Unmanaged []string `json:"unmanaged"`
}

// machine describes the machine, with the files that are exposed at this moment.
func (m membership) machine() Machine {
	return Machine{Name: m.Name, Server: m.Server, Exposed: private.Exposed(m.path)}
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
	m := membership{path: path}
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
