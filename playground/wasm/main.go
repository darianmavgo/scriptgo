//go:build js && wasm

package main

import (
	"bytes"
	"syscall/js"

	"scriptgo/pkg/runtime"
)

func runScriptGo(this js.Value, args []js.Value) any {
	if len(args) < 1 {
		return map[string]any{"error": "missing source code"}
	}
	src := args[0].String()
	emitOnly := len(args) >= 2 && args[1].Bool()

	var buf bytes.Buffer
	eng := runtime.NewEngine(runtime.Options{
		DBPath:   ":memory:",
		EmitOnly: emitOnly,
		Stdout:   &buf,
	})
	defer eng.Close()

	if err := eng.RunString("playground.sgo", src); err != nil {
		return map[string]any{
			"output": buf.String(),
			"error":  err.Error(),
		}
	}

	if emitOnly {
		return map[string]any{
			"output": eng.EmittedSQL(),
			"error":  "",
		}
	}
	return map[string]any{
		"output": buf.String(),
		"error":  "",
	}
}

func main() {
	js.Global().Set("runScriptGo", js.FuncOf(runScriptGo))
	select {}
}
