package test

import (
	"strings"
	"testing"
)

// What comes from the image has to be the same too, although nobody downloads it again.
func TestAppHasTheSameOptionsOnceItIsAppliedAgain(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web", "--memory", "64m", "--read-only", "--tmpfs", "/tmp", "--", "serve", "a b")
	unit := web.unitOfApp(created.ID)
	if !strings.Contains(unit, "docker-entrypoint.sh") {
		t.Fatalf("the unit does not name the entrypoint of the image, which this test is about:\n%s", unit)
	}
	web.editsUnit(created.ID, "RestartSec=1", "RestartSec=9")

	admin.changed("apply", "blog/web")
	if got := web.unitOfApp(created.ID); got != unit {
		t.Errorf("the unit is\n%s\nwant the one from before:\n%s", got, unit)
	}
}
