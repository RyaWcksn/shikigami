package main

import _ "embed"

//go:embed lib/onnxruntime.dll
var ortLib []byte

const ortName = "onnxruntime.dll"
