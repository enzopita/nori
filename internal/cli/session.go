package cli

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// session is the server a person signed in to. It holds the access token, so
// only that person can read its file.
type session struct {
	Address     string `json:"address"`
	AccessToken string `json:"access_token"`
}

func sessionPath() (string, error) {
	config, err := os.UserConfigDir()
	return filepath.Join(config, "nori", "session.json"), err
}

func loadSession() (session, error) {
	var s session
	path, err := sessionPath()
	if err != nil {
		return s, err
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return s, err
	}
	return s, json.Unmarshal(content, &s)
}

func (s session) save() error {
	path, err := sessionPath()
	if err != nil {
		return err
	}
	content, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	// A temporary file is readable only by its owner, and renaming it never
	// leaves half a session behind.
	file, err := os.CreateTemp(filepath.Dir(path), "session-")
	if err != nil {
		return err
	}
	_, err = file.Write(content)
	if err = errors.Join(err, file.Close()); err == nil {
		err = os.Rename(file.Name(), path)
	}
	if err != nil {
		return errors.Join(err, os.Remove(file.Name()))
	}
	return nil
}
