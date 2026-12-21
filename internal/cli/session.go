package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/client"
)

var errNotSignedIn = errors.New("you are not signed in: use nori login <address>")

// session is the server a person signed in to. It holds the access token, so
// only that person can read its file.
type session struct {
	Address     string `json:"address"`
	AccessToken string `json:"access_token"`
}

func sessionPath() (string, error) {
	config, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(config, "nori", "session.json"), nil
}

func loadSession() (session, error) {
	path, err := sessionPath()
	if err != nil {
		return session{}, err
	}
	content, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return session{}, errNotSignedIn
	}
	if err != nil {
		return session{}, err
	}
	var s session
	if err := json.Unmarshal(content, &s); err != nil {
		return session{}, fmt.Errorf("read %s: %w", path, err)
	}
	return s, nil
}

// signedIn returns what a command does, with a client of the server the person
// signed in to.
func signedIn(run func(command *cobra.Command, c *client.Client, args []string) error) func(*cobra.Command, []string) error {
	return func(command *cobra.Command, args []string) error {
		s, err := loadSession()
		if err != nil {
			return err
		}
		c, err := client.New(s.Address, s.AccessToken)
		if err != nil {
			return err
		}
		return run(command, c, args)
	}
}

func (s session) save() error {
	path, err := sessionPath()
	if err != nil {
		return err
	}
	content, err := json.Marshal(s) //nolint:gosec // G117: the token is kept on purpose
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	// A temporary file is readable only by its owner, and renaming it never
	// leaves half a session behind, once its content is on the disk.
	file, err := os.CreateTemp(filepath.Dir(path), "session-")
	if err != nil {
		return err
	}
	_, err = file.Write(content)
	if err := errors.Join(err, file.Sync(), file.Close()); err != nil {
		return errors.Join(err, os.Remove(file.Name()))
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return errors.Join(err, os.Remove(file.Name()))
	}
	return nil
}
