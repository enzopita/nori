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
	"github.com/enzopita/nori/internal/private"
)

var errNotSignedIn = errors.New("you are not signed in: use nori login <address>")

// session is the server a person signed in to. It holds the access token, so its
// file is created for that person only.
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

// sessionWarning is empty unless there is a session that other users can read.
func sessionWarning() string {
	path, err := sessionPath()
	if err != nil {
		return "" // there is no session without a path
	}
	return exposedWarning("your session, which has your access token", private.Exposed(path))
}

// signedIn returns what a command does, with a client of the server the person
// signed in to. It warns a person whose session others can read. A tool reads that
// only in the answers about the session, which are the ones of login and whoami.
func signedIn(run func(command *cobra.Command, c *client.Client, args []string) error) func(*cobra.Command, []string) error {
	return func(command *cobra.Command, args []string) error {
		s, err := loadSession()
		if err != nil {
			return err
		}
		warn(command, sessionWarning())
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
	file, err := private.Create(path)
	if err != nil {
		return err
	}
	return file.Replace(content)
}
