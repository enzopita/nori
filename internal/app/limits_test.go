package app_test

import (
	"strconv"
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
		t.Run(strconv.Itoa(len(name))+" characters", func(t *testing.T) {
			t.Parallel()
			_, err := app.Document{Image: "nginx", Variables: map[string]string{name: ""}}.Environment(nil)
			if (err == nil) != accepted {
				t.Errorf("it gives the error %v", err)
			}
		})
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
		t.Run(user, func(t *testing.T) {
			t.Parallel()
			err := app.Document{Image: image, User: user}.Check()
			if (err == nil) != accepted {
				t.Errorf("it gives the error %v", err)
			}
		})
	}
}

func TestIDOfAContainerHasLimits(t *testing.T) {
	t.Parallel()
	for length, accepted := range map[int]bool{11: false, 12: true, 64: true, 65: false} {
		t.Run(strconv.Itoa(length)+" digits", func(t *testing.T) {
			t.Parallel()
			line := app.LogLine{Stream: app.Stdout, Operation: strings.Repeat("a", 12), Container: strings.Repeat("0", length), At: time.Now()}
			if err := line.Check(); (err == nil) != accepted {
				t.Errorf("it gives the error %v", err)
			}
		})
	}
}

func TestPositionInALogHasTheDigitsOfTheJournal(t *testing.T) {
	t.Parallel()
	id := strings.Repeat("0", 32)
	number := strings.Repeat("f", 16)
	for position, accepted := range map[app.LogPosition]bool{
		app.LogPosition("s=" + id + ";i=1;b=" + id + ";m=2;t=3;x=4"):                                                true,
		app.LogPosition("s=" + id + ";i=" + number + ";b=" + id + ";m=" + number + ";t=" + number + ";x=" + number): true,
		app.LogPosition("s=" + id + "0;i=1;b=" + id + ";m=2;t=3;x=4"):                                               false,
		app.LogPosition("s=" + id[1:] + ";i=1;b=" + id + ";m=2;t=3;x=4"):                                            false,
		app.LogPosition("s=" + id + ";i=1;b=" + id[1:] + ";m=2;t=3;x=4"):                                            false,
		app.LogPosition("s=" + id + ";i=1;b=" + id + ";m=2;t=3;x=" + number + "f"):                                  false,
		app.LogPosition("s=" + id + ";i=" + number + "f;b=" + id + ";m=2;t=3;x=4"):                                  false,
		app.LogPosition("s=" + id + ";i=;b=" + id + ";m=2;t=3;x=4"):                                                 false,
		app.LogPosition("s=" + id + ";i=1;b=" + id + ";m=2;t=3"):                                                    false,
		app.LogPosition("i=1;s=" + id + ";b=" + id + ";m=2;t=3;x=4"):                                                false,
		app.LogPosition("s=" + id + ";i=1;b=" + id + ";m=2;t=3;x=g"):                                                false,
		"": false,
	} {
		t.Run(string(position), func(t *testing.T) {
			t.Parallel()
			if err := position.Check(); (err == nil) != accepted {
				t.Errorf("it gives the error %v", err)
			}
		})
	}
}
