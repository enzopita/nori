package test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// layerOf returns the ID that Podman gave to a layer of the registry, or nothing if it does
// not have it.
func (m *podmanMachine) layerOf(content []byte) string {
	m.t.Helper()
	list, err := os.ReadFile(m.storage("overlay-layers", "layers.json"))
	if err != nil {
		m.t.Fatal(err)
	}
	var layers []struct {
		ID     string `json:"id"`
		Digest string `json:"diff-digest"`
	}
	if err := json.Unmarshal(list, &layers); err != nil {
		m.t.Fatal(err)
	}
	for _, layer := range layers {
		if layer.Digest == digestOf(content) {
			return layer.ID
		}
	}
	return ""
}

// storage returns the path of something that Podman keeps with its images.
func (m *podmanMachine) storage(elements ...string) string {
	m.t.Helper()
	root := strings.TrimSpace(m.run("podman", "info", "--format", "{{.Store.GraphRoot}}"))
	return filepath.Join(append([]string{root}, elements...)...)
}

// losesLayer deletes the files of a layer that Podman has, as a loss of power can.
func (m *podmanMachine) losesLayer(content []byte) {
	m.t.Helper()
	layer := m.layerOf(content)
	if layer == "" {
		m.t.Fatal("Podman does not have the layer")
	}
	m.run("podman", "unshare", "rm", "-r", m.storage("overlay", layer))
}

// The tests of this file are not parallel, because nobody may download an image while Nori
// deletes what is left of another one.

func TestPodmanImageWithoutALayerIsDownloadedAgain(t *testing.T) { //nolint:paralleltest // the comment above says why
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	registry := m.startRegistry()
	damaged, other := serving("damaged"), serving("other")
	damaged.ownLayers = 1
	name := registry.push("damaged", damaged)
	admin.createdApp("blog/other", "--image", registry.push("other", other)) // whose layer the other image has too
	admin.createdApp("blog/web", "--image", name)
	admin.changed("stop", "blog/web")
	m.losesLayer(registry.ownLayer(0))
	if said, err := m.try("podman", "image", "inspect", name); err == nil {
		t.Fatalf("Podman still reads the image without its layer: %s", said)
	}

	admin.createdApp("blog/again", "--image", name)
	admin.changed("start", "blog/web")
	for app, want := range map[string]string{"again": "damaged", "web": "damaged", "other": "other"} {
		if got, err := m.fetch(admin.appNow(), "http://"+app+":8080"); err != nil {
			t.Fatalf("the app %s does not answer: %v", app, err)
		} else if got != want {
			t.Errorf("the app %s answers %q, want %q", app, got, want)
		}
	}
}

// Podman never lists that image, so it has none to delete, but takes the layers that it
// got as they are.
func TestPodmanInterruptedDownloadBeginsAgain(t *testing.T) { //nolint:paralleltest // the comment above says why
	m := newPodmanMachine(t)
	_, admin, agent := m.joinWithProjects("blog")
	registry := m.startRegistry()
	admin.createdApp("blog/other", "--image", registry.push("other", serving("other")))
	image := serving("whole")
	image.ownLayers = 3
	name := registry.push("whole", image)
	release := registry.holdLayer(registry.ownLayer(2))
	defer release()
	started := readJSON[appOperation](admin, "app", "create", "blog/web", "--image", name, "--no-wait")
	waitAtMost(t, operationPatience, "Podman has the layers before the last one", func() bool { return m.layerOf(registry.ownLayer(1)) != "" })
	kill(agent.cmd)
	<-agent.exited
	m.run("pkill", "--signal", "KILL", "--full", "podman .*pull .*"+name)
	release()
	m.losesLayer(registry.ownLayer(1))
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		t.Fatal(err)
	}
	m.edits(filepath.Join(m.data, "downloads.json"), strings.TrimSpace(string(boot)), "33a0ebd6-9e43-4e0c-8a4f-3f7c0c6f8d0b")
	if said, err := m.try("podman", "pull", name); err == nil {
		t.Fatalf("Podman downloads the image by itself: %s", said)
	}

	m.startAgent("agent", "--data", m.data)
	waitAtMost(t, operationPatience, "the operation ends", func() bool { return admin.operation(started.ID).EndedAt != "" })
	if o := admin.operation(started.ID); o.Result != "succeeded" {
		t.Fatalf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
	}
	for app, want := range map[string]string{"web": "whole", "other": "other"} {
		if got, err := m.fetch(admin.appNow(), "http://"+app+":8080"); err != nil {
			t.Fatalf("the app %s does not answer: %v", app, err)
		} else if got != want {
			t.Errorf("the app %s answers %q, want %q", app, got, want)
		}
	}
}
