package util

import (
	"runtime"
	"runtime/debug"
)

// FreeMemoryGC runs FreeOSMemory() and GC()
func FreeMemoryGC() {
	runtime.GC()
	debug.FreeOSMemory()
}
