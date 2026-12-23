package app

import (
	"errors"
	"fmt"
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
