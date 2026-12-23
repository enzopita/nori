package api

import (
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/store"
)

// OpenPort is a port of an app that is open on its machine.
type OpenPort struct {
	Container int    `json:"container" doc:"Port where the app listens in its container, over TCP"`
	Machine   int    `json:"machine" doc:"Port of the machine that leads there. The app has it until it is removed or changed, also while it is stopped"`
	Address   string `json:"address" doc:"Address of the port, which only what runs on the machine can reach, such as an SSH tunnel"`
}

// openPorts returns the ports that a document opens for an app.
func openPorts(document app.Document, of store.App) []OpenPort {
	open := []OpenPort{} // not nil, so that it is [] in JSON
	for _, port := range document.WithPorts(of.ChosenPorts).Ports {
		if port.Machine != 0 {
			open = append(open, OpenPort{Container: port.Container, Machine: port.Machine, Address: port.Address()})
		}
	}
	return open
}
