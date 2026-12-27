package main

import _ "embed"

//go:embed lib/libonnxruntime.so
var ortLib []byte

const ortName = "libonnxruntime.so"
