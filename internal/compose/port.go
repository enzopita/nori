package compose

import (
	"cmp"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"

	"github.com/enzopita/nori/internal/app"
)

// wantedPort is a port of the plan that has no place on the machine yet.
type wantedPort struct {
	service     string
	index       int   // in Document.Ports
	first, last int   // what the file asks for, or 0
	refused     error // why the app does not have the first one
}

func (s *service) portsOf(key said, value any) {
	items, isList := value.([]any)
	if !isList {
		s.stopAt(key, notCompose)
		return
	}
	isOpen := false
	for _, item := range items {
		loaded, ok := s.load(key, []any{item})
		if !ok {
			s.unreadPorts[s.name] = true
			continue
		}
		if slices.ContainsFunc(loaded.Ports, isNotTCP) { // so all of them, because a range has one protocol
			s.stopAt(key, "an app opens its ports only over TCP")
			continue
		}
		ofApp, ofMachine, ofAddress := s.givenPorts(item, loaded)
		for _, port := range loaded.Ports {
			first, last, err := portRange(port.Published)
			if err != nil || port.Target > app.LastPort {
				s.unreadPorts[s.name] = true
				s.stopAt(key, notCompose)
				continue
			}
			address, err := netip.ParseAddr(port.HostIP)
			isOpen = isOpen || err != nil || !address.IsLoopback() || len(ofAddress) != 0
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

func isNotTCP(port types.ServicePortConfig) bool {
	return port.Protocol != "" && port.Protocol != "tcp"
}

// givenPorts returns the names of the variables of the .env that give the port of the
// app, the one of the machine, and the address of the machine.
func (s *service) givenPorts(item any, loaded option) (ofApp, ofMachine, ofAddress []string) {
	if _, isLong := item.(map[string]any); !isLong {
		if len(loaded.texts) == 0 {
			return nil, nil, nil // a number, which has no variables
		}
		text := loaded.texts[0]
		value := text.Value()
		colon := strings.LastIndex(value, ":") // what is before it is of the machine
		machine := value[:max(colon, 0)]
		return text.slice(colon+1, len(value)).Hidden(), text.slice(0, len(machine)).Hidden(), text.slice(0, max(strings.LastIndex(machine, ":"), 0)).Hidden()
	}
	return s.givenIn("ports", item, "target"), s.givenIn("ports", item, "published"), s.givenIn("ports", item, "host_ip")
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

// choosePorts gives each port of an app one of the machine. The ones that a person chose
// come first, and then the ones that the file asks for, so that no other takes their place.
func (c *converter) choosePorts() {
	owners := map[int]string{} // of the ports that the plan has already
	unchosen := c.portsWithoutChoice(owners)
	isHidden := func(wanted *wantedPort) bool { return len(c.portOf(wanted).Machine.Given) != 0 }
	onMachine := "something on the machine"
	if slices.ContainsFunc(unchosen, isHidden) {
		onMachine = something // or whoever reads that it is not on the machine knows a hidden port
	}
	take := func(wanted *wantedPort, number int) error {
		if owner := owners[number]; owner != "" {
			return errors.New(owner + " has it already")
		}
		if number < app.FirstPort {
			return fmt.Errorf("the user nori cannot open a port below %d", app.FirstPort)
		}
		if !c.isFree(number) {
			return errors.New(onMachine + " has it already")
		}
		owners[number] = wanted.service
		if isHidden(wanted) {
			owners[number] = something // the plan does not say which port this service has
		}
		return nil
	}
	var others []*wantedPort
	for _, wanted := range unchosen {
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
		// The ones before count too, if everything after is taken.
		for _, from := range []int{start, firstChosen, app.FirstPort} {
			for number := from; number <= app.LastPort && port.Machine.Value == 0; number++ {
				if take(wanted, number) == nil {
					port.Machine.Value = number
				}
			}
		}
		if port.Machine.Value == 0 {
			c.stop(wanted.service, "ports", "no port of 127.0.0.1 is free on the machine for this one")
			continue
		}
		c.choose(wanted.service, "ports", wanted.whyMoved(port.Machine.Value, given), optionFor(wanted.service, port.Container))
	}
}

// portsWithoutChoice gives each port that a person chose to its place in the plan, writes
// down who has it, and returns the ports that nobody chose. If one cannot be as the person
// says, the import stops, and the plan has no other one instead.
func (c *converter) portsWithoutChoice(owners map[int]string) []*wantedPort {
	type opened struct { // a port of a container
		service string
		number  int
	}
	inFile, chosen, isSaid := map[opened][]*wantedPort{}, map[opened]int{}, map[opened]bool{}
	for _, choice := range c.choices.Ports {
		chosen[opened{choice.Service, choice.Container}]++
	}
	for _, wanted := range c.ports {
		at := opened{wanted.service, c.portOf(wanted).Container.Value}
		inFile[at] = append(inFile[at], wanted)
		if chosen[at] != 0 { // what the file says does not count
			c.portOf(wanted).Machine = Number[int]{}
		}
	}
	for _, choice := range c.choices.Ports {
		at := opened{choice.Service, choice.Container}
		stop := func(text said) { c.stop(choice.Service, "ports", text) }
		if c.apps[choice.Service] == nil && !c.left[choice.Service] {
			stop = func(text said) { c.stopOnce("ports", text) }
		}
		switch found := inFile[at]; {
		case chosen[at] > 1:
			if !isSaid[at] {
				stop("--port sets this container port more than once")
			}
			isSaid[at] = true
		case len(found) == 0 && c.unreadPorts[choice.Service]:
			// It can be the port that has no value yet, or that already stops the import.
		case len(found) != 1:
			stop("--port must match one TCP port of a service in the plan")
		case owners[choice.Machine] != "":
			stop("--port gives the same machine port to two mappings")
		default:
			owners[choice.Machine] = choice.Service
			c.portOf(found[0]).Machine = Number[int]{Value: choice.Machine}
			if !c.isFree(choice.Machine) {
				stop("the machine port chosen with --port is already in use")
				continue
			}
			c.choose(choice.Service, "ports", say("the machine port is %s because --port says so", amount(choice.Machine)))
		}
	}
	return slices.DeleteFunc(slices.Clone(c.ports), func(wanted *wantedPort) bool {
		return chosen[opened{wanted.service, c.portOf(wanted).Container.Value}] != 0
	})
}

// optionFor returns the option that chooses the port of the machine for one of a service.
func optionFor(service string, container Number[int]) said {
	var number said = "<container-port>"
	if len(container.Given) == 0 {
		number = amount(container.Value)
	}
	return say("--port %s=<machine-port>:%s", written(service), number)
}

// isFree reports whether nothing on the machine has a port of 127.0.0.1.
func (c *converter) isFree(port int) bool {
	return c.machine.FreePort == nil || c.machine.FreePort(port)
}

func (c *converter) portOf(wanted *wantedPort) *Port {
	return &c.apps[wanted.service].Document.Ports[wanted.index]
}

// whyMoved says why Nori chose a port of the machine. The variables of the .env that give
// the port that the file asks for are the given ones.
func (w *wantedPort) whyMoved(chosen int, given []string) said {
	switch {
	case len(given) != 0:
		// The exact reason would say something about the port.
		return say("it is %s, because the machine cannot open the port that %s gives, or something has it already", amount(chosen), listed(given))
	case w.first == 0:
		return say("the file does not say which port of the machine to use, so it is %s", amount(chosen))
	}
	asked := amount(w.first)
	if w.last != w.first {
		asked = say("%s-%s", asked, amount(w.last))
	}
	return say("it is %s and not %s, because %s", amount(chosen), asked, reason(w.refused))
}

// something has a port that another app cannot have, and the plan does not say what it is.
const something = "something"

// firstChosen is where Nori starts to look for a port, unless the file has one.
const firstChosen = 8000
