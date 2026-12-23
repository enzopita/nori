package podman

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/enzopita/nori/internal/private"
)

// Reach is how far the last operation got that began to change what an app has or runs.
//
// The machine keeps it with the app, and not with the data of the agent. So it shows that
// the record of an operation is from a backup of the agent, and that nobody knows what
// happened since.
type Reach struct {
	Operation string `json:"operation"`
	Far       int    `json:"far"` // which only grows, in the count of whoever keeps it
}

const reachName = "last-operation.json"

// ReachOf returns what the last operation of an app reached. It is empty if none began to
// change the app.
func ReachOf(appID string) (Reach, error) {
	path, err := reachPath(appID)
	if err != nil {
		return Reach{}, err
	}
	content, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Reach{}, nil
	}
	if err != nil {
		return Reach{}, err
	}
	var last Reach
	if err := json.Unmarshal(content, &last); err != nil {
		return Reach{}, fmt.Errorf("what Nori keeps of the last operation of the app %s is damaged: %w", appID, err)
	}
	return last, nil
}

// KeepReach keeps what an operation of an app reached, which is the last one from now on.
func KeepReach(appID string, last Reach) error {
	path, err := reachPath(appID)
	if err != nil {
		return err
	}
	content, err := json.Marshal(last)
	if err != nil {
		return err
	}
	if err := private.RemoveUnfinished(path); err != nil {
		return err
	}
	return replace(path, content)
}

func reachPath(appID string) (string, error) {
	folder, err := filesOf(appID)
	return filepath.Join(folder, reachName), err
}
