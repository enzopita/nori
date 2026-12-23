package app

import (
	"errors"
	"fmt"
	"net"
	"strconv"
)

// Loopback is the only address of a machine where an app opens ports. It answers
// only to what runs on that machine.
const Loopback = "127.0.0.1"

// FirstPort is the first port of a machine that an app can have. Linux keeps the
// ones before it for root, on a machine that nori doctor finds ready.
const FirstPort = 80

// LastPort is the last port that there is.
const LastPort = 65535

// maxPorts is far more than an app opens. The machine tries each one.
const maxPorts = 100

// Port is a port of a container that is also open on Loopback, over TCP. It has no
// address on purpose: nothing that a person writes opens a port on another one.
type Port struct {
	Container int `json:"container" minimum:"1" maximum:"65535" doc:"Port where the app listens in its container, over TCP"`
	Machine   int `json:"machine,omitempty" minimum:"80" maximum:"65535" doc:"Port of 127.0.0.1 on the machine that leads there. If it is missing, Nori chooses one that is free, and the app keeps it"`
}

// Address is where the machine reaches the port, which it has to have already.
func (p Port) Address() string { return net.JoinHostPort(Loopback, strconv.Itoa(p.Machine)) }

// WithPorts returns the document with a port of the machine wherever a person chose
// none, which is the one that Nori chose for that port of the container. It leaves
// out what Nori did not choose.
func (d Document) WithPorts(chosen map[int]int) Document {
	ports := make([]Port, len(d.Ports))
	for i, port := range d.Ports {
		if port.Machine == 0 {
			port.Machine = chosen[port.Container]
		}
		ports[i] = port
	}
	d.Ports = ports
	return d
}

var (
	errContainerPort = fmt.Errorf("a port of a container goes from 1 to %d", LastPort)
	errMachinePort   = fmt.Errorf("an app can have the ports of its machine from %d to %d, because the ones before need root", FirstPort, LastPort)
	errRepeatedPort  = errors.New("the app has this port twice")
	errTooManyPorts  = fmt.Errorf("an app opens at most %d ports", maxPorts)
)

// CheckPorts returns an InvalidError if the document has a port that no app can have.
func (d Document) CheckPorts() error {
	if len(d.Ports) > maxPorts {
		return InvalidError{"ports", errTooManyPorts}
	}
	ofContainer, ofMachine := map[int]bool{}, map[int]bool{}
	for i, port := range d.Ports {
		option := PortOption(i)
		switch {
		case port.Container < 1 || port.Container > LastPort:
			return InvalidError{option + ".container", errContainerPort}
		case ofContainer[port.Container]:
			return InvalidError{option + ".container", errRepeatedPort}
		}
		ofContainer[port.Container] = true
		if port.Machine == 0 {
			continue // Nori chooses it
		}
		switch {
		case port.Machine < FirstPort || port.Machine > LastPort:
			return InvalidError{option + ".machine", errMachinePort}
		case ofMachine[port.Machine]:
			return InvalidError{option + ".machine", errRepeatedPort}
		}
		ofMachine[port.Machine] = true
	}
	return nil
}

// PortOption names a port of a document, by where it is among the others.
func PortOption(index int) string { return fmt.Sprintf("ports[%d]", index) }

// UsedPort is a port of Loopback on a machine that something there has now.
type UsedPort struct {
	Port      int    `json:"port"`
	Container string `json:"container,omitempty"` // name of the one that has it, if a container does
	App       string `json:"app,omitempty"`       // ID of the app of Nori whose container that is, if it is one
}

// Check returns why what a machine says of the port is not safe to show, if it is
// not.
func (p UsedPort) Check() error {
	if p.Container != Printable(p.Container) {
		return errors.New("the machine has a port in a container whose name is not safe to show")
	}
	if p.App != "" && !IsID(p.App) {
		return errors.New("the machine has a port in an app with an ID that Nori does not create")
	}
	return nil
}
