package main

// #include <malloc.h>
//
// // Go moves work between threads and glibc gives each thread its own pool, so every thread that ran
// // the detector kept about 20 MB. One shared pool is enough here. glibc only reads this before the
// // second thread starts, hence a constructor.
// __attribute__((constructor)) static void onePool(void) { mallopt(M_ARENA_MAX, 1); }
import "C"

import (
	_ "embed"
	"runtime/debug"
)

//go:embed lib/libonnxruntime.so
var ortLib []byte

const ortName = "libonnxruntime.so"

// trimMemory gives back what loading the model left behind; glibc keeps it otherwise.
func trimMemory() {
	C.malloc_trim(0)
	debug.FreeOSMemory()
}
