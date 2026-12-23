package compose

import (
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"

	"github.com/enzopita/nori/internal/app"
)

// wantedPort is a port of the plan that has no place on the machine yet.
type wantedPort struct {
	service     string
	index       int // in Document.Ports
	first, last int // what the file asks for, or 0
}

func (s *service) portsOf(key string, value any) {
	items, isList := value.([]any)
	if !isList {
		s.stopAt(key, notCompose)
		return
	}
	isOpen := false
	for _, item := range items {
		loaded, ok := s.load(key, []any{item})
		if !ok {
			continue
		}
		ofApp, ofMachine := s.givenPorts(item, loaded)
		for _, port := range loaded.Ports {
			if port.Protocol != "" && port.Protocol != "tcp" {
				s.stopAt(key, "an app opens its ports only over TCP")
				continue
			}
			first, last, err := portRange(port.Published)
			if err != nil || port.Target > app.LastPort {
				s.stopAt(key, notCompose)
				continue
			}
			address, err := netip.ParseAddr(port.HostIP)
			isOpen = isOpen || err != nil || !address.IsLoopback()
			s.ports = append(s.ports, &wantedPort{s.name, len(s.document.Ports), first, last})
			s.document.Ports = append(s.document.Ports, Port{
				Container: Number[int]{int(port.Target), ofApp}, Machine: Number[int]{Given: ofMachine},
			})
		}
	}
	if isOpen {
		s.differ(s.name, key, "it opens only on 127.0.0.1, and not to the network. An SSH tunnel reaches it")
	}
}

// givenPorts returns the names of the variables of the .env that give the port of the
// app, and the one of the machine.
func (s *service) givenPorts(item any, loaded option) (ofApp, ofMachine []string) {
	configuration, isLong := item.(map[string]any)
	if !isLong {
		if len(loaded.texts) == 0 {
			return nil, nil // a number, which has no variables
		}
		text := loaded.texts[0]
		value := text.Value()
		colon := strings.LastIndex(value, ":") // what is before it is of the machine
		return text.slice(colon+1, len(value)).Hidden(), text.slice(0, max(colon, 0)).Hidden()
	}
	for key, given := range map[string]*[]string{"target": &ofApp, "published": &ofMachine} {
		if text, isText := configuration[key].(string); isText {
			found, _ := s.expandPlain("ports", text)
			*given = found.Hidden()
		}
	}
	return ofApp, ofMachine
}

// portRange reads the port of the machine in the file, which can be a range to choose
// one from, or nothing.
func portRange(text string) (first, last int, err error) {
	if text == "" {
		return 0, 0, nil
	}
	low, high, isRange := strings.Cut(text, "-")
	if first, err = strconv.Atoi(low); err != nil {
		return 0, 0, err
	}
	last = first
	if isRange {
		if last, err = strconv.Atoi(high); err != nil {
			return 0, 0, err
		}
	}
	if first < 0 || last > app.LastPort || first > last {
		return 0, 0, errors.New("it is not a range of ports")
	}
	return first, last, nil
}

// choosePorts gives each port of an app one of the machine. The ones that the file asks
// for come first, so that no other takes their place.
func (c *converter) choosePorts() {
	taken := map[int]bool{}
	take := func(port int) bool {
		if port < app.FirstPort || taken[port] || c.machine.FreePort != nil && !c.machine.FreePort(port) {
			return false
		}
		taken[port] = true
		return true
	}
	var others []*wantedPort
	for _, wanted := range c.ports {
		port := &c.apps[wanted.service].Document.Ports[wanted.index]
		isFound := false
		for number := wanted.first; number != 0 && number <= wanted.last && !isFound; number++ {
			if take(number) {
				port.Machine.Value, isFound = number, true
			}
		}
		if !isFound {
			others = append(others, wanted)
		}
	}
	for _, wanted := range others {
		port := &c.apps[wanted.service].Document.Ports[wanted.index]
		given := strings.Join(port.Machine.Given, ", ")
		isHidden := given != ""
		// A port that is near the one of the .env would show it.
		start := firstChosen
		if wanted.first != 0 && !isHidden {
			start = wanted.first + 1
			if wanted.first < 1024 {
				start = firstChosen + wanted.first // 80 becomes 8080
			}
		}
		chosen := 0
		for number := start; number <= app.LastPort && chosen == 0; number++ {
			if take(number) {
				chosen = number
			}
		}
		if chosen == 0 {
			c.stop(wanted.service, "ports", "no port of 127.0.0.1 is free on the machine for this one")
			continue
		}
		port.Machine = Number[int]{Value: chosen}
		switch {
		case wanted.first == 0:
			c.choose(wanted.service, "ports", fmt.Sprintf("the file does not say which port of the machine to use, so it is %d", chosen))
		case isHidden:
			c.choose(wanted.service, "ports", fmt.Sprintf("the port that %s gives is not free on 127.0.0.1, so it is %d", given, chosen))
		default:
			c.choose(wanted.service, "ports", fmt.Sprintf("%d is not free on 127.0.0.1, so it is %d", wanted.first, chosen))
		}
	}
}

// checkPorts refuses the ports that no app can have. The rules are the ones of the
// document of an app.
func (c *converter) checkPorts() {
	for _, name := range c.names {
		var ports []app.Port
		for _, port := range c.apps[name].Document.Ports {
			ports = append(ports, app.Port{Container: port.Container.Value, Machine: port.Machine.Value})
		}
		if err := whyInvalid(app.Document{Ports: ports}.CheckPorts()); err != nil {
			c.stop(name, "ports", err.Error())
		}
	}
}

// firstChosen is where Nori starts to look for a port, unless the file has one.
const firstChosen = 8000
