package store

import (
	"log/slog"
	"os"

	"golang.org/x/sys/unix"
	"modernc.org/libc"
)

// The library that SQLite allocates with keeps what SQLite frees, for the next time that
// it needs as much. It does so for each size, a power of two from smallestRegion on: up to
// keptRegions bytes in regions of that size, or one region if a single one has more. So a
// server that wrote or read a large document once would keep a copy of it for good. The
// largest region is for a document of the largest size.
const (
	smallestRegion = 64 << 10
	largestRegion  = 16 << 20
	keptRegions    = 4 << 20
)

// idleConnections is how many connections to the database can rest, which is what Go
// starts with too.
const idleConnections = 2

// giveBackMemory gives back to the system what SQLite freed. The library has no way to ask
// for that. But whoever allocates as much gets those regions, and can say that nobody needs
// what they have. It only empties what it allocated itself, so if another version of the
// library keeps memory in another way, this gives back less and breaks nothing.
//
// The connections that rest go first. What they keep is small, but it is all over the
// regions that the others left. The next query connects again.
func (s *Store) giveBackMemory() {
	s.db.SetMaxIdleConns(0)
	s.db.SetMaxIdleConns(idleConnections)
	tls := libc.NewTLS()
	defer tls.Close()
	for size := libc.Tsize_t(smallestRegion); size <= largestRegion; size *= 2 {
		regions := make([]uintptr, max(1, keptRegions/size))
		for i := range regions { // all of them at once, or it would be the same one each time
			regions[i] = libc.Xmalloc(tls, size-regionHeader)
		}
		for _, region := range regions {
			empty(tls, region)
			libc.Xfree(tls, region)
		}
	}
}

// regionHeader is more than what the library writes at the start of a region.
const regionHeader = 64

// empty gives the whole pages of an allocation back to the system. They are full of zeros
// if something uses them again.
func empty(tls *libc.TLS, allocated uintptr) {
	if allocated == 0 {
		return // the system had no memory to give
	}
	page := uintptr(os.Getpagesize())
	start := (allocated + page - 1) / page * page
	end := (allocated + uintptr(libc.Xmalloc_usable_size(tls, allocated))) / page * page
	if start >= end {
		return
	}
	if _, _, failed := unix.Syscall(unix.SYS_MADVISE, start, end-start, unix.MADV_DONTNEED); failed != 0 {
		slog.Error("could not give memory back to the system", "error", failed)
	}
}
