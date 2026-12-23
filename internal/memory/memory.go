// Package memory gives memory back to the system, for the apps.
package memory

import (
	"net/http"
	"runtime"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"time"
)

// pause is how long to wait before giving memory back, because what takes a lot of it
// often comes several times in a row.
const pause = 2 * time.Second

var giveBack = stopped(time.AfterFunc(pause, func() {
	runtime.GC() // what a sync.Pool keeps, such as the buffer of a request, only goes with the second one
	debug.FreeOSMemory()
	for range attempts {
		if !takeHidden() {
			break
		}
		debug.FreeOSMemory()
	}
	if give := outsideGo.Load(); give != nil {
		(*give)()
	}
}))

// outsideGo gives back what Go does not know about.
var outsideGo atomic.Pointer[func()]

// AlsoGiveBack sets what gives back the memory of a library that does not get it from Go,
// each time that this package gives memory back.
func AlsoGiveBack(give func()) { outsideGo.Store(&give) }

const (
	// worthTaking is how much free memory can stay before takeHidden looks for it.
	worthTaking = 1 << 20
	// attempts is how often it does, because Go can hide some again meanwhile.
	attempts = 3
	// taken is how much takeHidden asks for at a time. It is more than the 32 KiB from
	// which on Go gives each request pages of its own.
	taken = 40 << 10
)

// takeHidden uses free memory that FreeOSMemory did not give back, and frees it again. It
// reports whether there was some.
//
// Go keeps its memory in pieces of 4 MB, and gives back what is free in them also by
// itself. That marks a piece as done although something was freed there meanwhile, and
// FreeOSMemory then skips it until something else in it is freed. A server that rests
// frees nothing, so it kept up to 8 MB.
func takeHidden() bool {
	var now runtime.MemStats
	runtime.ReadMemStats(&now)
	hidden := func() bool { return now.HeapIdle-now.HeapReleased >= worthTaking }
	if !hidden() {
		return false
	}
	// Nothing writes to these, so what was given back already does not come back.
	free := make([]strings.Builder, now.HeapIdle/taken)
	for i := range free {
		free[i].Grow(taken)
		if i%25 == 0 { // about 1 MB
			if runtime.ReadMemStats(&now); !hidden() {
				break
			}
		}
	}
	runtime.KeepAlive(free)
	return true
}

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
			if r.ContentLength < 0 || r.ContentLength > large || counted.written > large {
				GiveBackSoon()
			}
		}()
		next.ServeHTTP(counted, r)
	})
}

// counter counts what a handler answers with.
type counter struct {
	http.ResponseWriter
	written int64
}

func (c *counter) Write(p []byte) (int, error) {
	n, err := c.ResponseWriter.Write(p)
	c.written += int64(n)
	return n, err
}

// Unwrap lets http.ResponseController find what the answer can do besides.
func (c *counter) Unwrap() http.ResponseWriter { return c.ResponseWriter }
