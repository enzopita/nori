package podman

import "testing"

// Only the real systemd says 0 of an app that failed, and only sometimes.
func TestExitCodeThatSystemdMissedTakesThePlaceOfNoOther(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ before, now, want string }{
		"the first one":               {"", "1", "1"},
		"another one":                 {"1", "2", "2"},
		"zero after another one":      {"1", "0", "1"},
		"zero, and there is no other": {"", "0", "0"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := lastExitCode(test.before, test.now); got != test.want {
				t.Errorf("the exit code after %q and %q is %q, want %q", test.before, test.now, got, test.want)
			}
		})
	}
}
