// Package sandbox runs one reviewed, embedded WebAssembly rule. It does not
// expose a shell, an upload API or a host filesystem. A new interpreter per
// call prevents mutable memory and globals from surviving the invocation.
package sandbox

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"slices"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
)

var ErrModule = errors.New("rejected calculation module")

// The complete Wasm module, kept in source so the executable bytes can be
// reviewed beside their text equivalent. Subtract two booleans rather than
// two amounts, avoiding overflow at the signed integer boundaries.
//
// (module
//
//	(func (export "compare") (param i64 i64) (result i32)
//	  (i32.sub (i64.gt_s (local.get 0) (local.get 1))
//	           (i64.lt_s (local.get 0) (local.get 1)))))
var compareModule = []byte{
	0, 0x61, 0x73, 0x6d, 1, 0, 0, 0,
	1, 7, 1, 0x60, 2, 0x7e, 0x7e, 1, 0x7f,
	3, 2, 1, 0,
	7, 11, 1, 7, 'c', 'o', 'm', 'p', 'a', 'r', 'e', 0, 0,
	10, 15, 1, 13, 0, 0x20, 0, 0x20, 1, 0x55, 0x20, 0, 0x20, 1, 0x53, 0x6b, 0x0b,
}

// Compare returns -1, 0 or 1. Callers independently verify the result before
// accepting it into a business receipt. Only this pinned rule is callable.
func Compare(parent context.Context, current, previous int64) (int32, error) {
	ctx, cancel := context.WithTimeout(parent, 100*time.Millisecond)
	defer cancel()
	return run(ctx, compareModule, current, previous)
}

// sections permits only types, functions, optional linear memory, exports
// and code. In particular, imports, tables, initializers and start sections
// are rejected before compilation. Wazero performs full Wasm validation.
func sections(b []byte) bool {
	if len(b) < 8 || len(b) > 32<<10 || !bytes.Equal(b[:8], []byte("\x00asm\x01\x00\x00\x00")) {
		return false
	}
	for b = b[8:]; len(b) > 0; {
		switch b[0] {
		case 1, 3, 5, 7, 10:
		default:
			return false
		}
		n, k := binary.Uvarint(b[1:])
		if k <= 0 || k > 5 {
			return false
		}
		// Consume the decoded header first. Compare unsigned lengths and
		// slice directly only after proving that the body fits.
		b = b[1+k:]
		if n > uint64(len(b)) {
			return false
		}
		b = b[n:]
	}
	return true
}

func run(ctx context.Context, b []byte, a, c int64) (int32, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if !sections(b) {
		return 0, ErrModule
	}
	cfg := wazero.NewRuntimeConfigInterpreter().WithMemoryLimitPages(2).
		WithCoreFeatures(api.CoreFeaturesV1).WithDebugInfoEnabled(false).WithCloseOnContextDone(true)
	rt := wazero.NewRuntimeWithConfig(ctx, cfg)
	defer rt.Close(context.Background())
	compiled, err := rt.CompileModule(ctx, b)
	if err != nil {
		return 0, ErrModule
	}
	exports := compiled.ExportedFunctions()
	fn := exports["compare"]
	if len(exports) != 1 || fn == nil || len(compiled.ExportedMemories()) != 0 ||
		!slices.Equal(fn.ParamTypes(), []api.ValueType{api.ValueTypeI64, api.ValueTypeI64}) ||
		!slices.Equal(fn.ResultTypes(), []api.ValueType{api.ValueTypeI32}) {
		return 0, ErrModule
	}
	module, err := rt.InstantiateModule(ctx, compiled, wazero.NewModuleConfig().WithStartFunctions())
	if err != nil {
		return 0, ErrModule
	}
	out, err := module.ExportedFunction("compare").Call(ctx, api.EncodeI64(a), api.EncodeI64(c))
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	if err != nil || len(out) != 1 {
		return 0, ErrModule
	}
	value := api.DecodeI32(out[0])
	if value < -1 || value > 1 {
		return 0, ErrModule
	}
	return value, nil
}
