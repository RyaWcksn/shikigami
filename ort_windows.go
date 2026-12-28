package main

import (
	_ "embed"
	"runtime/debug"
)

//go:embed lib/onnxruntime.dll
var ortLib []byte

const ortName = "onnxruntime.dll"

func trimMemory() { debug.FreeOSMemory() }
