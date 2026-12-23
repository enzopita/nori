package podman

import (
	"strings"
	"testing"
)

func TestNameOfAnOptionSaysWhatTheAppReceives(t *testing.T) {
	t.Parallel()
	longest, longestOption := strings.Repeat("A", 128), strings.Repeat("A", 64)
	for _, test := range []struct{ about, name, value, want string }{
		{"a variable", "Environment", "PORT=80", "Environment PORT"},
		{"a variable in quotes", "Environment", `"PORT=80"`, "Environment PORT"},
		{"the longest variable", "Environment", longest + "=1", "Environment " + longest},
		{"a variable that is too long", "Environment", longest + "A=1", "Environment"},
		{"a secret in a variable", "Secret", "id,type=env,target=TOKEN", "Secret TOKEN"},
		{"a secret in a file", "Secret", "id,target=/run/secrets/a,mode=400", "Secret /run/secrets/a"},
		{"a secret in the longest variable", "Secret", "id,target=" + longest, "Secret " + longest},
		{"a secret in a variable that is too long", "Secret", "id,target=" + longest + "A", "Secret"},
		{"a secret in the longest path", "Secret", "id,target=/" + longest[1:], "Secret /" + longest[1:]},
		{"a secret in a path that is too long", "Secret", "id,target=/" + longest, "Secret"},
		{"another option", "Image", "nginx", "Image"},
		{"the longest option", longestOption, "", longestOption},
		{"an option that is too long", longestOption + "A", "", ""},
		{"no option", "a value", "", ""},
	} {
		t.Run(test.about, func(t *testing.T) {
			t.Parallel()
			if got := nameOf(test.name, test.value); got != test.want {
				t.Errorf("got %q, want %q", got, test.want)
			}
		})
	}
}
