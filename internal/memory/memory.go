// Package memory gives memory back to the system, for the apps.
package memory

import (
	"net/http"
	"runtime"
	"runtime/debug"
	"sync/atomic"
	"time"
)

const (
	// garbagePercent is how much garbage piles up, compared with the memory in use. Go lets
	// it reach 100 by itself, and 4 MB in any case, which is more than an agent uses. Then
	// the garbage of many callers exceeds the budget of memory.
	garbagePercent = 30
	// maxProcessors is how many processors a process uses at the same time. Go keeps free
	// memory for each one, which it does not always give back, so an idle process would need
	// more on a larger machine.
	maxProcessors = 2
)

// UseLittle makes this process take less memory for more work of the processor. The
// server and the agent have little to do, and the apps need the memory.
func UseLittle() {
	debug.SetGCPercent(garbagePercent)
	runtime.GOMAXPROCS(min(runtime.GOMAXPROCS(0), maxProcessors))
}

// pause is how long to wait before giving memory back, because what takes a lot of it
// often comes several times in a row.
const pause = 2 * time.Second

var giveBack = stopped(time.AfterFunc(pause, func() {
	runtime.GC() // what a sync.Pool keeps, such as the buffer of a request, only goes with the second one
	debug.FreeOSMemory()
	giveBackSkipped()
	if give := outsideGo.Load(); give != nil {
		(*give)()
	}
}))

// outsideGo gives back what Go does not know about.
var outsideGo atomic.Pointer[func()]

// AlsoGiveBack sets what gives back the memory of a library that does not get it from Go,
// each time that this package gives memory back.
func AlsoGiveBack(give func()) { outsideGo.Store(&give) }

func stopped(timer *time.Timer) *time.Timer {
	timer.Stop()
	return timer
}

// GiveBackSoon gives back to the system, in a moment, the memory that this process
// needed and does not need any more. Go would keep it for minutes.
func GiveBackSoon() { giveBack.Reset(pause) }

// large is how many bytes a request or an answer has to have to leave memory worth
// giving back.
const large = 256 << 10

// GiveBackAfterLarge gives back what the large requests and answers of a handler needed.
func GiveBackAfterLarge(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		counted := &counter{ResponseWriter: w}
		defer func() {
			// A request does not always say how large it is.
			if r.ContentLength < 0 || r.ContentLength > large || counted.isLarge {
				GiveBackSoon()
			}
		}()
		next.ServeHTTP(counted, r)
	})
}

// counter counts what a handler answers with.
type counter struct {
	http.ResponseWriter
	written int64 // since it last gave memory back
	isLarge bool
}

func (c *counter) Write(p []byte) (int, error) {
	n, err := c.ResponseWriter.Write(p)
	c.written += int64(n)
	if c.written > large {
		// The log of an app that someone follows has no end, but it can pause for hours.
		c.written, c.isLarge = 0, true
		GiveBackSoon()
	}
	return n, err
}

// Unwrap lets http.ResponseController find what the answer can do besides.
func (c *counter) Unwrap() http.ResponseWriter { return c.ResponseWriter }
