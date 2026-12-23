package compose

import (
	"cmp"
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
	index       int   // in Document.Ports
	first, last int   // what the file asks for, or 0
	refused     error // why the app does not have the first one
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
			s.ports = append(s.ports, &wantedPort{service: s.name, index: len(s.document.Ports), first: first, last: last})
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
	owners := map[int]string{} // of the ports that the plan has already
	take := func(wanted *wantedPort, number int) error {
		if owner := owners[number]; owner != "" {
			return errors.New(owner + " has it already")
		}
		if number < app.FirstPort {
			return fmt.Errorf("the user nori cannot open a port below %d", app.FirstPort)
		}
		if c.machine.FreePort != nil && !c.machine.FreePort(number) {
			return errors.New("something on the machine has it already")
		}
		owners[number] = wanted.service
		if len(c.portOf(wanted).Machine.Given) != 0 {
			owners[number] = "something" // the plan does not say which port this service has
		}
		return nil
	}
	var others []*wantedPort
	for _, wanted := range c.ports {
		port := c.portOf(wanted)
		for number := wanted.first; number != 0 && number <= wanted.last && port.Machine.Value == 0; number++ {
			err := take(wanted, number)
			if err == nil {
				port.Machine.Value = number
			}
			wanted.refused = cmp.Or(wanted.refused, err)
		}
		if port.Machine.Value == 0 {
			others = append(others, wanted)
		}
	}
	for _, wanted := range others {
		port := c.portOf(wanted)
		given := port.Machine.Given
		// A port that is near the one of the .env would show it.
		start := firstChosen
		if wanted.first != 0 && len(given) == 0 {
			start = wanted.first + 1
			if wanted.first < 1024 {
				start = firstChosen + wanted.first // 80 becomes 8080
			}
		}
		port.Machine = Number[int]{}
		for number := start; number <= app.LastPort && port.Machine.Value == 0; number++ {
			if take(wanted, number) == nil {
				port.Machine.Value = number
			}
		}
		if port.Machine.Value == 0 {
			c.stop(wanted.service, "ports", "no port of 127.0.0.1 is free on the machine for this one")
			continue
		}
		c.choose(wanted.service, "ports", wanted.whyMoved(port.Machine.Value, given))
	}
}

func (c *converter) portOf(wanted *wantedPort) *Port {
	return &c.apps[wanted.service].Document.Ports[wanted.index]
}

// whyMoved says why Nori chose a port of the machine, and what to change to have another
// one, because no option does that. The variables of the .env that give the port that the
// file asks for are the given ones.
func (w *wantedPort) whyMoved(chosen int, given []string) string {
	asked := strconv.Itoa(w.first)
	if w.last != w.first {
		asked += "-" + strconv.Itoa(w.last)
	}
	switch names := strings.Join(given, ", "); {
	case w.first == 0:
		return fmt.Sprintf(
			"the file does not say which port of the machine to use, so it is %d. To choose another one, write it in ports of the Compose file, as in 8080:80", chosen)
	case names != "":
		// The exact reason would say something about the port.
		return fmt.Sprintf(
			"it is %d, because the machine cannot open the port that %s gives, or something has it already. To choose another one, give %s another value", chosen, names, names)
	default:
		return fmt.Sprintf("it is %d and not %s, because %s. To choose another one, change it in ports of the Compose file", chosen, asked, w.refused)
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
