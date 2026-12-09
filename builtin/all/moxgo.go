//go:build !arm

package all

// moxgo runs ONNX Runtime through purego, and purego links the binary
// dynamically. The headless ARMv5 build (make cli_headless) stays static,
// so it runs on any ARMv5 Linux, whatever its libc: 32-bit ARM goes
// without moxgo.
import _ "github.com/projectqai/hydris/builtin/moxgo"
