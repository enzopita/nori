package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// restartTask is the task of Windows that starts SharedAccess again. An administrator made it, and
// this user may start it, as docs/agents/virtual-machines.md says.
const restartTask = "Restart SharedAccess"

// hyperV is what the runs on this computer share when Multipass uses Hyper-V.
type hyperV struct{}

// holdLock waits for a lock of Windows, says so, and has it until its input ends. That is also
// when the run is killed, and Windows gives the lock to the next one if this program is.
const holdLock = `$lock = New-Object Threading.Mutex $false, 'Global\nori-test-NAME'
try {
  if (-not $lock.WaitOne(0)) { 'waiting'; [void]$lock.WaitOne() }
} catch [Threading.AbandonedMutexException] { }
'locked'
[void][Console]::In.ReadToEnd()
$lock.ReleaseMutex()`

// Lock works between runs from Windows and from WSL, because both start the PowerShell of Windows.
func (hyperV) Lock(ctx context.Context, name string) (unlock func(), err error) {
	// The lock outlives ctx: an interrupted run deletes its machines before it ends.
	holder := powershell(context.WithoutCancel(ctx), strings.ReplaceAll(holdLock, "NAME", name))
	stdin, err := holder.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := holder.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := holder.Start(); err != nil {
		return nil, err
	}
	locked := make(chan error, 1)
	go func() {
		lines := bufio.NewScanner(stdout)
		for lines.Scan() {
			switch lines.Text() {
			case "locked":
				locked <- nil
				return
			case "waiting":
				fmt.Printf("Waiting for another run (%s)\n", name)
			}
		}
		locked <- errors.Join(fmt.Errorf("cannot lock %s", name), lines.Err())
	}()
	unlock = func() {
		stdin.Close()
		holder.Wait() //nolint:errcheck // the lock ends with the program, however that ended
	}
	select {
	case err = <-locked:
	case <-ctx.Done():
		err = ctx.Err()
		holder.Process.Kill() //nolint:errcheck // it can have ended
	}
	if err != nil {
		unlock()
		return nil, err
	}
	return unlock, nil
}

// CanRestart reports whether an administrator made the task.
func (hyperV) CanRestart(ctx context.Context) bool {
	return exec.CommandContext(ctx, "schtasks.exe", "/query", "/tn", restartTask).Run() == nil
}

// Restart starts the task, which returns before the service runs again.
func (hyperV) Restart(ctx context.Context) error {
	before, err := serviceProcess(ctx)
	if err != nil {
		return err
	}
	fmt.Println("Windows gives no addresses, so its service SharedAccess starts again")
	if output, err := exec.CommandContext(ctx, "schtasks.exe", "/run", "/tn", restartTask).CombinedOutput(); err != nil {
		return fmt.Errorf("cannot start the task %s: %w\n%s", restartTask, err, output)
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	for {
		if now, err := serviceProcess(ctx); err == nil && now != "" && now != before {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("SharedAccess did not start again: %w", ctx.Err())
		case <-time.After(time.Second):
		}
	}
}

// serviceProcess returns the ID of the process of SharedAccess, or nothing if it does not run.
func serviceProcess(ctx context.Context) (string, error) {
	output, err := powershell(ctx, `Get-CimInstance Win32_Service -Filter 'Name=''SharedAccess''' |
		Where-Object State -eq 'Running' | ForEach-Object ProcessId`).Output()
	if err != nil {
		return "", fmt.Errorf("cannot ask Windows for SharedAccess: %w", err)
	}
	return strings.TrimSpace(string(output)), nil
}

func powershell(ctx context.Context, script string) *exec.Cmd {
	return exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
}

// otherSystem is where the runs share nothing, and every machine gets an address.
type otherSystem struct{}

func (otherSystem) Lock(context.Context, string) (func(), error) { return func() {}, nil }
func (otherSystem) CanRestart(context.Context) bool              { return false }
func (otherSystem) Restart(context.Context) error                { return nil }
