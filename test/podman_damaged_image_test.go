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

// The test is not parallel, because nobody may download an image meanwhile.
func TestPodmanImageWithoutALayerIsDownloadedAgain(t *testing.T) { //nolint:paralleltest // the comment says why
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
		if got, err := m.fetch(admin.appNow(), "http://"+app+":8080"); err != nil || got != want {
			t.Errorf("the app %s answers %q (%v), want %q", app, got, err, want)
		}
	}
}
