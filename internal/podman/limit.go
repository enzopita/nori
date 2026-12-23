package podman

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/systemd"
)

// checkLimits returns why this machine cannot apply a limit of a document, if it cannot.
// Podman would start the app without the limit, or with a lower one, and say nothing.
func checkLimits(ctx context.Context, d app.Document) error {
	if err := checkControllers(ctx, d); err != nil {
		return err
	}
	return checkUlimits(ctx, d.Ulimits)
}

// checkControllers returns why the machine cannot limit what the app uses as a whole.
// Linux does it with a controller for each thing, which the systemd of the machine has to
// give to the user.
func checkControllers(ctx context.Context, d app.Document) error {
	if d.Memory == 0 && d.CPUs == 0 && d.Processes == 0 {
		return nil
	}
	output, err := run(ctx, "info", "--format", "json")
	if err != nil {
		return fmt.Errorf("cannot find out which limits the machine can apply: %w", err)
	}
	var info struct {
		Host struct {
			Manager     string   `json:"cgroupManager"`
			Controllers []string `json:"cgroupControllers"`
		} `json:"host"`
	}
	if err := json.Unmarshal(output, &info); err != nil {
		return fmt.Errorf("cannot read what Podman says of the machine: %w", err)
	}
	for _, limit := range []struct {
		isSet            bool
		controller, what string
	}{{d.Memory != 0, "memory", "the memory"}, {d.CPUs != 0, "cpu", "the CPUs"}, {d.Processes != 0, "pids", "the processes"}} {
		if !limit.isSet || info.Host.Manager == "systemd" && slices.Contains(info.Host.Controllers, limit.controller) {
			continue
		}
		return fmt.Errorf("the machine cannot limit %s of an app, because systemd does not let the user do it. nori doctor says how to solve this", limit.what)
	}
	return nil
}

// checkUlimits returns an error for the first limit of a process that is above the one
// that the systemd of the user has, which is the most that it can give to anything.
func checkUlimits(ctx context.Context, wanted []app.Ulimit) error {
	if len(wanted) == 0 {
		return nil
	}
	properties := make([]string, 0, len(wanted))
	for _, limit := range wanted {
		properties = append(properties, "DefaultLimit"+strings.ToUpper(limit.Name))
	}
	output, err := systemd.Control(ctx, "show", "--property="+strings.Join(properties, ","))
	if err != nil {
		return fmt.Errorf("cannot find out which limits the machine can apply: %w", err)
	}
	found := readProperties(output)
	for i, limit := range wanted {
		text := found[properties[i]]
		if text == "infinity" {
			continue
		}
		most, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return fmt.Errorf("systemd does not say which limit of %s it can give", limit.Name)
		}
		if limit.Hard == app.Unlimited || limit.Hard > most {
			return fmt.Errorf("the machine cannot give a limit of %s above %d to an app, because the user of Nori cannot have more. "+
				"Limit%s in /etc/systemd/system/user@.service.d/limits.conf changes that, once the machine starts again", limit.Name, most, strings.ToUpper(limit.Name))
		}
	}
	return nil
}
