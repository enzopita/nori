package test

import (
	"slices"
	"strings"
	"testing"
)

// saysLost is why nothing was changed on a machine whose Podman does not know anymore of
// which project some volumes are.
func saysLost(ids ...string) string {
	for i, id := range ids {
		ids[i] = volumePrefix + id
	}
	slices.Sort(ids)
	return "the machine has volumes whose project Podman does not know anymore, so nothing was changed: " + strings.Join(ids, ", ") +
		". See “If Podman reports database damage” in the Nori guide."
}

func TestVolumeThatPodmanForgotIsNotDeleted(t *testing.T) {
	t.Parallel()
	_, admin, web, _ := startServerWithUnusedVolume(t)
	unused, kept := admin.volumeNamed("blog/data"), web.keptVolumes()
	remembers := web.forgetsVolumes()

	checkFailure(t, admin.deleteVolume("blog/data", "--yes", "--json"), "failed", "the volume blog/data was not deleted: "+saysLost(unused.ID))
	if got := web.keptVolumes(); !slices.Equal(got, kept) {
		t.Errorf("the machine has the volumes %v, want %v", got, kept)
	}
	if left := admin.volumeNamed("blog/data"); left.ID != unused.ID {
		t.Errorf("the server has the volume %+v, want %+v", left, unused)
	}

	remembers()
	if r := admin.deleteVolume("blog/data", "--yes"); r.exitCode != 0 {
		t.Errorf("with the database from before, volume delete exited with %d: %s", r.exitCode, r.stderr)
	}
}

func TestProjectWhoseVolumesPodmanForgotIsNotRemoved(t *testing.T) {
	t.Parallel()
	for name, meanwhile := range map[string]func(web *computer, used string){
		"with a new database":                        func(*computer, string) {},
		"after the unit of the app brought one back": (*computer).bringsBackVolume,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web, _ := startServerWithUnusedVolume(t)
			used, unused := admin.volumeNamed("blog/pages").ID, admin.volumeNamed("blog/data").ID
			before := append(web.traces(), web.keptVolumes()...)
			web.forgetsVolumes()
			meanwhile(web, used)

			r := admin.removeProject("blog", "--yes", "--delete-volumes", "--json")
			checkFailure(t, r, "failed", "the project blog was not removed, and is as it was", saysLost(used, unused))
			if got := append(web.traces(), web.keptVolumes()...); !slices.Equal(got, before) {
				t.Errorf("the machine has %v, want %v", got, before)
			}
			if state := admin.appNow().State; state != "running" {
				t.Errorf("the app is %s, want running", state)
			}
		})
	}
}

// One of the volumes can be of another project with the same range of user IDs.
func TestAppIsNotCreatedOnAMachineThatForgotAVolume(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	volume := admin.createdApp("blog/web", "--volume", "data:/data").Volumes[0].ID
	before := append(web.traces(), web.keptVolumes()...)
	web.forgetsVolumes()

	r := admin.createApp("blog/api", "--image", "nginx:1.29", "--json")
	checkFailure(t, r, "failed", "the app blog/api was not created: "+saysLost(volume))
	if got := append(web.traces(), web.keptVolumes()...); !slices.Equal(got, before) {
		t.Errorf("the machine has %v, want %v", got, before)
	}
}

func TestAppWhoseVolumePodmanForgotIsAsItWas(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"change", "apply"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			created := admin.createdApp("blog/web", "--volume", "data:/data")
			web.forgetsVolumes()

			r := admin.change(action, "blog/web", append(argumentsOf[action], "--json")...)
			checkFailure(t, r, "failed", saysLost(created.Volumes[0].ID))
			if got := web.listedVolumes(); len(got) != 0 {
				t.Errorf("Podman has the volumes %v, want no empty one in the place of the one from before", got)
			}
			if got := web.containersOf(created.ID); got != 1 {
				t.Errorf("the app had %d containers, want the one from before", got)
			}
		})
	}
}

// The unit of an app brings its volume back when it starts with a new database, and Podman
// then has no label of it.
func TestAppWhoseVolumeLostItsLabelsIsAsItWas(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"change", "apply"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			created := admin.createdApp("blog/web", "--volume", "data:/data")
			web.forgetsVolumes()
			web.bringsBackVolume(created.Volumes[0].ID)

			r := admin.change(action, "blog/web", append(argumentsOf[action], "--json")...)
			checkFailure(t, r, "failed", saysLost(created.Volumes[0].ID))
			if got := web.containersOf(created.ID); got != 1 {
				t.Errorf("the app had %d containers, want the one from before", got)
			}
		})
	}
}

func TestAppDoesNotGetAVolumeOfSomeoneElse(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	name := volumePrefix + admin.createdApp("blog/web", "--volume", "data:/data").Volumes[0].ID
	web.hasVolumeOfAnother(name)

	r := admin.change("change", "blog/web", "--variable", "A=1", "--json")
	checkFailure(t, r, "failed", "the machine has the volume "+name+", which Nori did not create for this app")
}

func TestVolumeThatLostItsLabelsIsNotDeleted(t *testing.T) {
	t.Parallel()
	_, admin, web, _ := startServerWithUnusedVolume(t)
	unused, kept := admin.volumeNamed("blog/data").ID, web.keptVolumes()
	web.forgetsVolumes()
	web.bringsBackVolume(unused)

	checkFailure(t, admin.deleteVolume("blog/data", "--yes", "--json"), "failed", "the volume blog/data was not deleted: "+saysLost(unused))
	if got := web.keptVolumes(); !slices.Equal(got, kept) {
		t.Errorf("the machine has the volumes %v, want %v", got, kept)
	}
}

func TestVolumeThatPodmanForgotStaysOneOfAForgottenMachine(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	created := i.admin.createdApp("blog/web", "--volume", "data:/data")
	i.admin.changed("remove", "blog/web")
	remembers := i.web.forgetsVolumes()
	i.comesBack()
	remembers()

	i.admin.createdApp("blog/web", "--volume", "data:/data")
	if r := i.admin.removeProject("blog", "--yes", "--delete-volumes"); r.exitCode != 0 {
		t.Fatalf("project remove exited with %d: %s", r.exitCode, r.stderr)
	}
	if got, want := i.web.keptVolumes(), []string{volumePrefix + created.Volumes[0].ID}; !slices.Equal(got, want) {
		t.Errorf("the machine has the volumes %v, want only %v, which nobody confirmed", got, want)
	}
}

func TestAppIsCreatedWhilePodmanDeletesAVolume(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createdApp("blog/db", "--volume", "data:/data")
	admin.changed("remove", "blog/db")
	web.deletesVolumesWith(forgetsVolume + waitsToGoOn)
	deletion := readJSON[appOperation](admin, "volume", "delete", "blog/data", "--yes", "--no-wait")
	web.waitForDeletion(0)

	admin.createdApp("blog/web")
	web.deletesVolumesWith("")
	web.goesOn()
	admin.ended(deletion.ID)
}
