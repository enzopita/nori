package podman

import (
	"os"
	"path/filepath"
)

// filesOf returns the folder of the machine with what Nori keeps of an app, besides its
// unit. It is not with the data of the agent, because it goes with the app: an agent
// that was restored from an older copy finds it as it is.
func filesOf(appID string) (string, error) {
	data := os.Getenv("XDG_DATA_HOME")
	if !filepath.IsAbs(data) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		data = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(data, "nori-apps", appID), nil
}

// removeFiles removes what Nori keeps of an app, if anything.
func removeFiles(appID string) error {
	folder, err := filesOf(appID)
	if err != nil {
		return err
	}
	return os.RemoveAll(folder)
}
