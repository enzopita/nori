package doctor

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/journal"
)

// checkJournal looks at whether Nori can read what the apps write, which goes to the
// journal of the machine. One that is only in memory shows it to nobody but the
// administrators of the machine.
func (m machine) checkJournal(ctx context.Context) *api.Problem {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, err := journal.Check(ctx)
	if err == nil {
		return nil
	}
	reason := fmt.Sprintf("cannot tell whether %s can read the logs of the apps: %v", m.user.Username, err)
	if errors.Is(err, journal.ErrUnreadable) {
		reason = fmt.Sprintf("%s cannot read what it writes in the journal, so nobody could read the logs of the apps. "+
			"The command keeps the journal on the disk, where each regular user, with an ID from 1000 on, can read their own lines",
			m.user.Username)
	}
	const settings = "/etc/systemd/journald.conf.d"
	return problemOf("journal")(reason, fmt.Sprintf(`sudo mkdir -p %s && printf '[Journal]\nStorage=persistent\nSplitMode=uid\n' | sudo tee %[1]s/90-nori.conf`+
		" && sudo systemctl restart systemd-journald && sudo journalctl --flush", settings))
}
