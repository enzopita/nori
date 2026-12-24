package app

import (
	"errors"
	"fmt"
	"regexp"
)

// MaxName is how long the name of an app can be, as a part of a host name.
const MaxName = 63

// NamePattern is how the name of an app is written, which NameDescription says.
var NamePattern = regexp.MustCompile("^[a-z0-9][a-z0-9_-]*$")

// NameDescription completes "it needs to be".
const NameDescription = "made of lowercase letters, digits, hyphens and underscores, and to start with a letter or a digit"

// likeAddress takes the numbers that a program takes for an IP address: 123 is
// 0.0.0.123, and 0x10 is 0.0.0.16.
var likeAddress = regexp.MustCompile("^([0-9]+|0x[0-9a-f]*)$")

// CheckName returns why an app cannot have a name, if it cannot, without the name.
func CheckName(name string) error {
	if name == "localhost" || likeAddress.MatchString(name) {
		return errors.New("it cannot be the name of an app: the other apps use the name to reach it, and programs take localhost and numbers for an address")
	}
	if len(name) > MaxName || !NamePattern.MatchString(name) {
		return fmt.Errorf("it cannot be the name of an app: it needs to be %s, with at most %d characters", NameDescription, MaxName)
	}
	return nil
}
