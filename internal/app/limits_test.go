package app_test

import (
	"strings"
	"testing"
	"time"

	"github.com/enzopita/nori/internal/app"
)

func TestNameOfAVariableHasALimit(t *testing.T) {
	t.Parallel()
	for name, accepted := range map[string]bool{
		"N" + strings.Repeat("a", 254): true,
		"N" + strings.Repeat("a", 255): false,
	} {
		_, err := app.Document{Image: "nginx", Variables: map[string]string{name: ""}}.Environment(nil)
		if (err == nil) != accepted {
			t.Errorf("a name with %d characters gives the error %v", len(name), err)
		}
	}
}

func TestNameOfAUserHasALimit(t *testing.T) {
	t.Parallel()
	longest, tooLong := strings.Repeat("a", 64), strings.Repeat("a", 65)
	for user, accepted := range map[string]bool{
		longest:                 true,
		longest + ":" + longest: true,
		tooLong:                 false,
		tooLong + ":a":          false,
		"a:" + tooLong:          false,
	} {
		err := app.Document{Image: image, User: user}.Check()
		if (err == nil) != accepted {
			t.Errorf("the user %s gives the error %v", user, err)
		}
	}
}

func TestIDOfAContainerHasLimits(t *testing.T) {
	t.Parallel()
	for length, accepted := range map[int]bool{11: false, 12: true, 64: true, 65: false} {
		line := app.LogLine{Stream: app.Stdout, Operation: strings.Repeat("a", 12), Container: strings.Repeat("0", length), At: time.Now()}
		if err := line.Check(); (err == nil) != accepted {
			t.Errorf("an ID with %d digits gives the error %v", length, err)
		}
	}
}
