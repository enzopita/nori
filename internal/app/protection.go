package app

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// AllCapabilities is every capability that Linux has, in the options about them.
const AllCapabilities = "ALL"

// capabilities are the ones that Linux has.
var capabilities = strings.Fields(`AUDIT_CONTROL AUDIT_READ AUDIT_WRITE BLOCK_SUSPEND BPF CHECKPOINT_RESTORE CHOWN DAC_OVERRIDE DAC_READ_SEARCH
	FOWNER FSETID IPC_LOCK IPC_OWNER KILL LEASE LINUX_IMMUTABLE MAC_ADMIN MAC_OVERRIDE MKNOD NET_ADMIN NET_BIND_SERVICE NET_BROADCAST NET_RAW
	PERFMON SETFCAP SETGID SETPCAP SETUID SYSLOG SYS_ADMIN SYS_BOOT SYS_CHROOT SYS_MODULE SYS_NICE SYS_PACCT SYS_PTRACE SYS_RAWIO SYS_RESOURCE
	SYS_TIME SYS_TTY_CONFIG WAKE_ALARM`)

// usualCapabilities are the ones that Podman gives to every app.
var usualCapabilities = strings.Fields("CHOWN DAC_OVERRIDE FOWNER FSETID KILL NET_BIND_SERVICE SETFCAP SETGID SETPCAP SETUID SYS_CHROOT")

// Relaxed is which protections of every app a document takes away (ADR 0007), as its
// options say it. The zero value takes none.
type Relaxed struct {
	AddCapabilities   []string `json:"add_capabilities,omitempty" doc:"Capabilities that Podman does not give to every app"`
	GainNewPrivileges bool     `json:"gain_new_privileges,omitempty" doc:"Whether a program of the app can gain more privileges than the app started with"`
}

// Any reports whether there is any.
func (r Relaxed) Any() bool { return len(r.AddCapabilities) > 0 || r.GainNewPrivileges }

// With returns what one of the two takes away, or both.
func (r Relaxed) With(other Relaxed) Relaxed {
	capabilities := slices.Clone(r.AddCapabilities)
	for _, capability := range other.AddCapabilities {
		if !slices.Contains(capabilities, capability) {
			capabilities = append(capabilities, capability)
		}
	}
	return Relaxed{AddCapabilities: capabilities, GainNewPrivileges: r.GainNewPrivileges || other.GainNewPrivileges}
}

// String names the options with what they take away, for a person.
func (r Relaxed) String() string {
	var options []string
	if len(r.AddCapabilities) > 0 {
		options = append(options, "add_capabilities="+strings.Join(r.AddCapabilities, ","))
	}
	if r.GainNewPrivileges {
		options = append(options, "gain_new_privileges")
	}
	return strings.Join(options, " and ")
}

// RelaxedByAction is which protections an action takes away, as the audit log keeps it.
type RelaxedByAction struct {
	Relaxed // from all its apps together
	// Apps says it for each app of an import, by its name. Any other action is about one
	// app, which its entry in the audit log names already.
	Apps map[string]Relaxed `json:"apps,omitempty" doc:"Which app of an import relaxes what, by the name of the app. The entry of any other action has its only app as the target"`
}

// WithApp returns what the action takes away with one more app of an import.
func (r RelaxedByAction) WithApp(name string, relaxed Relaxed) RelaxedByAction {
	apps := map[string]Relaxed{name: relaxed}
	maps.Copy(apps, r.Apps)
	return RelaxedByAction{Relaxed: r.With(relaxed), Apps: apps}
}

// String names the options with what they take away, for a person, and the apps if it has
// them.
func (r RelaxedByAction) String() string {
	if len(r.Apps) == 0 {
		return r.Relaxed.String()
	}
	var apps []string
	for _, name := range slices.Sorted(maps.Keys(r.Apps)) {
		apps = append(apps, r.Apps[name].String()+" in "+name)
	}
	return strings.Join(apps, ", ")
}

// Relaxed returns which protections the document takes away. An app that adds only
// capabilities of every app has no more than the others, even if it drops the rest.
func (d Document) Relaxed() Relaxed {
	more := slices.DeleteFunc(slices.Clone(d.AddCapabilities), func(name string) bool { return slices.Contains(usualCapabilities, name) })
	return Relaxed{AddCapabilities: more, GainNewPrivileges: d.GainNewPrivileges}
}

var (
	errCapability      = fmt.Errorf("it is not a capability that Linux has, such as NET_ADMIN, or %s", AllCapabilities)
	errCapabilityTwice = errors.New("the app has this capability twice")
	errAddedCapability = errors.New("the app also adds this capability")
)

// CapabilityName returns the name of a capability as a document has it. Docker also takes
// it in lowercase, and with CAP_ before it.
func CapabilityName(text string) string {
	return strings.TrimPrefix(strings.ToUpper(text), "CAP_")
}

// checkCapabilities returns an InvalidError for the first capability that no app can have
// or lose, or that is there twice. Podman refuses to add and drop the same one.
func (d Document) checkCapabilities() error {
	for _, list := range []struct {
		option string
		names  []string
	}{{"add_capabilities", d.AddCapabilities}, {"drop_capabilities", d.DropCapabilities}} {
		for i, name := range list.names {
			option := fmt.Sprintf("%s[%d]", list.option, i)
			switch {
			case name != AllCapabilities && !slices.Contains(capabilities, name):
				return InvalidError{option, errCapability}
			case slices.Contains(list.names[:i], name):
				return InvalidError{option, errCapabilityTwice}
			}
		}
	}
	for i, name := range d.DropCapabilities {
		if slices.Contains(d.AddCapabilities, name) {
			return InvalidError{fmt.Sprintf("drop_capabilities[%d]", i), errAddedCapability}
		}
	}
	return nil
}
