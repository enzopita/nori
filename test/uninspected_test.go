package test

import (
	"strings"
	"testing"
)

func TestAppGoesBackIfPodmanDoesNotSayWhetherItHasAHealthCheck(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	before := admin.createdApp("blog/web")
	web.breaksPodmanFor(`container\ inspect\ *`, "if /bin/grep -q A=new \"$HOME/unit-in-container-"+appPrefix+before.ID+"\"; then "+hangs+"; fi")

	r := admin.change("change", "blog/web", "--variable", "A=new", "--json")
	operation := admin.operation(parseFailure(t, r.stderr).Operation)
	if want := "cannot read whether the container has a health check: no answer from Podman in time"; operation.Result != "undone" || !strings.Contains(operation.Reason, want) {
		t.Errorf("the operation has %s (%s), want undone, because %s", operation.Result, operation.Reason, want)
	}
	if now := admin.appNow(); now.State != "running" || *now.Revision != *before.Revision || len(now.Drift) != 0 {
		t.Errorf("the app is %+v, want it running as before", now)
	}
}
