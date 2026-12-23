package memory

import (
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"strings"
)

// Go gives free memory back in regions of 4 MiB, and skips the ones that it calls empty.
// While much memory comes and goes, it can call a region empty after it looked only at the
// beginning of it: in mgcscavenge.go of Go 1.27.5, find begins in the middle of a region,
// and scavengeOne then marks all of it. From then on, debug.FreeOSMemory skips what is free
// in the rest, until something frees memory there again. After documents of the largest
// size, a server kept up to 5 MB like that for good, and sometimes nothing.

const (
	// tolerated is how much free memory can stay. The processor that asks for the rest
	// keeps up to 64 pages of 8 KiB for itself.
	tolerated = 512 << 10
	// blockSize is small enough to fit in what is free of a region, and large enough to
	// cover the free memory of a server with some hundreds of blocks.
	blockSize = 256 << 10
	// attempts is how often to try. Go can skip memory again meanwhile, but in hundreds of
	// tries two were always enough.
	attempts = 3
)

// giveBackSkipped gives back the free memory that debug.FreeOSMemory skipped, if it is
// much: it takes that memory and lets it go, so Go looks at those regions again.
func giveBackSkipped() {
	for range attempts {
		if measure(freeMemory) <= tolerated {
			return
		}
		take()
		debug.FreeOSMemory()
	}
}

// take takes memory until none is left that is free and was not given back. Go takes the
// lowest free address first, so it fills every gap that a block fits in before the heap
// grows. When it does grow, what is left is in smaller gaps, and take stops.
func take() {
	size := measure(wholeHeap...)
	var blocks []*strings.Builder
	for measure(freeMemory) > tolerated && measure(wholeHeap...) <= size {
		// A strings.Builder does not write to what it asks for, so this uses no memory of
		// the system. With make, Go would fill it with zeros.
		block := new(strings.Builder)
		block.Grow(blockSize)
		blocks = append(blocks, block)
	}
	runtime.KeepAlive(blocks) // or Go could give the same memory to each one
}

// freeMemory is what is free and was not given back to the system.
const freeMemory = "/memory/classes/heap/free:bytes"

// wholeHeap has every part of the heap, also what was given back.
var wholeHeap = []string{
	freeMemory,
	"/memory/classes/heap/objects:bytes",
	"/memory/classes/heap/released:bytes",
	"/memory/classes/heap/stacks:bytes",
	"/memory/classes/heap/unused:bytes",
}

// measure returns how many bytes some parts of the memory have together.
func measure(parts ...string) uint64 {
	samples := make([]metrics.Sample, len(parts))
	for i, part := range parts {
		samples[i].Name = part
	}
	metrics.Read(samples)
	var total uint64
	for _, sample := range samples {
		total += sample.Value.Uint64()
	}
	return total
}
