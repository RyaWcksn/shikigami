//go:build !windows && !linux

package main

// Not embedded here (macOS): the library is loaded from next to the executable.
var ortLib []byte

const ortName = "libonnxruntime.dylib"

func trimMemory() { debug.FreeOSMemory() }
