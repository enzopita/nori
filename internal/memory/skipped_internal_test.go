package memory

import (
	"math/rand/v2"
	"runtime"
	"runtime/debug"
	"testing"
	"time"
)

// TestGivesBackWhatGoSkips uses the package from the inside, because only a process knows
// what its own Go skipped. The tests of the memory budget look at the whole command, and
// only some of their servers have the problem.
func TestGivesBackWhatGoSkips(t *testing.T) { //nolint:paralleltest // it measures the memory of the whole process
	// As the server has them.
	percent, processors := debug.SetGCPercent(garbagePercent), runtime.GOMAXPROCS(maxProcessors)
	t.Cleanup(func() {
		debug.SetGCPercent(percent)
		runtime.GOMAXPROCS(processors)
	})

	const much = 1 << 20
	skipped := uint64(0)
	for end := time.Now().Add(20 * time.Second); skipped < much; skipped = measure(freeMemory) {
		if time.Now().After(end) {
			t.Skip("Go gave everything back each time. If this is so in every run, giveBackSkipped is not necessary anymore")
		}
		useMuchMemory()
		runtime.GC()
		debug.FreeOSMemory()
	}

	giveBackSkipped()
	if left := measure(freeMemory); left > tolerated {
		t.Errorf("%d bytes are free and were not given back, want at most %d. Go had skipped %d", left, tolerated, skipped)
	}
}

// useMuchMemory uses memory as a server does with large documents, and needs none of it
// at the end.
func useMuchMemory() {
	var documents [6][]byte
	var rows [][]byte
	for range 40 {
		document := make([]byte, 1<<10+rand.IntN(8<<20))
		documents[rand.IntN(len(documents))] = document
		for range 200 {
			rows = append(rows, make([]byte, 1000))
		}
		if len(rows) > 5000 {
			rows = nil
		}
		time.Sleep(3 * time.Millisecond) // Go gives memory back by itself only while nothing uses the processor
	}
	runtime.KeepAlive(documents)
	runtime.KeepAlive(rows)
}
