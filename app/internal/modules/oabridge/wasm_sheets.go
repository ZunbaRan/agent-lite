package oabridge

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
)

// wasmSheetsEngine runs `open_artifacts_sheets_bg.wasm` in pure Go via wazero
// (CGO_ENABLED=0, cross-platform macOS & Windows, zero Node.js).
type wasmSheetsEngine struct {
	mu      sync.Mutex
	ctx     context.Context
	rt      wazero.Runtime
	mod     api.Module
	startAt time.Time

	fnMalloc              api.Function
	fnRealloc             api.Function
	fnFree                api.Function
	fnSessionNew          api.Function
	fnSessionFree         api.Function
	fnSessionAnswer       api.Function
	fnSessionAnswerCells  api.Function
	fnUtilityAnswer       api.Function
	fnFunctionDescs       api.Function

	activeTake func(bytes []byte, meta string)
	lastThrow  string
}

var (
	globalWasmOnce   sync.Once
	globalWasmEngine *wasmSheetsEngine
	globalWasmErr    error
)

func getWasmSheetsEngine() (*wasmSheetsEngine, error) {
	globalWasmOnce.Do(func() {
		globalWasmEngine, globalWasmErr = newWasmSheetsEngine()
	})
	return globalWasmEngine, globalWasmErr
}

func newWasmSheetsEngine() (*wasmSheetsEngine, error) {
	wasmBytes, err := sheetsWasmBytes()
	if err != nil {
		return nil, err
	}
	ctx := context.Background()
	// Use wazero's pure-Go interpreter rather than mmap(MAP_JIT) compilation so
	// `open_artifacts_sheets_bg.wasm` runs safely under macOS Hardened Runtime
	// (`codesign --options runtime`) without requiring `allow-jit` entitlements.
	cfg := wazero.NewRuntimeConfigInterpreter()
	rt := wazero.NewRuntimeWithConfig(ctx, cfg)
	eng := &wasmSheetsEngine{
		ctx:     ctx,
		rt:      rt,
		startAt: time.Now(),
	}

	readWasmString := func(m api.Module, ptr, length uint32) string {
		if length == 0 || m == nil || m.Memory() == nil {
			return ""
		}
		buf, ok := m.Memory().Read(ptr, length)
		if !ok {
			return ""
		}
		return string(buf)
	}

	_, err = rt.NewHostModuleBuilder("./open_artifacts_sheets_bg.js").
		NewFunctionBuilder().
		WithGoModuleFunction(api.GoModuleFunc(func(_ context.Context, m api.Module, stack []uint64) {
			msg := readWasmString(m, api.DecodeU32(stack[0]), api.DecodeU32(stack[1]))
			eng.lastThrow = msg
			panic(wasmThrowError{msg: msg})
		}), []api.ValueType{api.ValueTypeI32, api.ValueTypeI32}, nil).
		Export("__wbg___wbindgen_throw_81fc77679af83bc6").
		NewFunctionBuilder().
		WithGoModuleFunction(api.GoModuleFunc(func(_ context.Context, m api.Module, stack []uint64) {
			_ = readWasmString(m, api.DecodeU32(stack[0]), api.DecodeU32(stack[1]))
		}), []api.ValueType{api.ValueTypeI32, api.ValueTypeI32}, nil).
		Export("__wbg_error_bbc98be7ebd4ebfb").
		NewFunctionBuilder().
		WithGoModuleFunction(api.GoModuleFunc(func(_ context.Context, _ api.Module, stack []uint64) {
			ms := float64(time.Since(eng.startAt).Microseconds()) / 1000.0
			stack[0] = api.EncodeF64(ms)
		}), nil, []api.ValueType{api.ValueTypeF64}).
		Export("__wbg_now_c6b3f0c6751395a7").
		NewFunctionBuilder().
		WithGoModuleFunction(api.GoModuleFunc(func(_ context.Context, m api.Module, stack []uint64) {
			if eng.activeTake == nil || m == nil || m.Memory() == nil {
				return
			}
			bPtr, bLen := api.DecodeU32(stack[1]), api.DecodeU32(stack[2])
			sPtr, sLen := api.DecodeU32(stack[3]), api.DecodeU32(stack[4])
			var rawCopy []byte
			if bLen > 0 {
				if raw, ok := m.Memory().Read(bPtr, bLen); ok {
					rawCopy = append([]byte(nil), raw...)
				}
			}
			meta := readWasmString(m, sPtr, sLen)
			eng.activeTake(rawCopy, meta)
		}), []api.ValueType{api.ValueTypeExternref, api.ValueTypeI32, api.ValueTypeI32, api.ValueTypeI32, api.ValueTypeI32}, nil).
		Export("__wbg_take_f608e8aa973d4a20").
		NewFunctionBuilder().
		WithGoModuleFunction(api.GoModuleFunc(func(_ context.Context, _ api.Module, _ []uint64) {
			// wasm-bindgen initializes externref slots for undefined/null/true/false;
			// JSON ABI calls use linear memory strings only.
		}), nil, nil).
		Export("__wbindgen_init_externref_table").
		Instantiate(ctx)
	if err != nil {
		_ = rt.Close(ctx)
		return nil, fmt.Errorf("instantiate sheets host imports: %w", err)
	}

	compiled, err := rt.CompileModule(ctx, wasmBytes)
	if err != nil {
		_ = rt.Close(ctx)
		return nil, fmt.Errorf("compile open_artifacts_sheets_bg.wasm: %w", err)
	}
	// Do not auto-invoke _start if present; invoke __wbindgen_start explicitly.
	modCfg := wazero.NewModuleConfig().WithStartFunctions()
	mod, err := rt.InstantiateModule(ctx, compiled, modCfg)
	if err != nil {
		_ = rt.Close(ctx)
		return nil, fmt.Errorf("instantiate open_artifacts_sheets_bg.wasm: %w", err)
	}
	eng.mod = mod
	eng.fnMalloc = mod.ExportedFunction("__wbindgen_malloc")
	eng.fnRealloc = mod.ExportedFunction("__wbindgen_realloc")
	eng.fnFree = mod.ExportedFunction("__wbindgen_free")
	eng.fnSessionNew = mod.ExportedFunction("workbooksession_new")
	eng.fnSessionFree = mod.ExportedFunction("__wbg_workbooksession_free")
	eng.fnSessionAnswer = mod.ExportedFunction("workbooksession_answerJson")
	eng.fnSessionAnswerCells = mod.ExportedFunction("workbooksession_answerWithCells")
	eng.fnUtilityAnswer = mod.ExportedFunction("answerUtilityRequestJson")
	eng.fnFunctionDescs = mod.ExportedFunction("functionDescriptionsJson")

	if eng.fnMalloc == nil || eng.fnFree == nil || eng.fnSessionNew == nil || eng.fnSessionAnswer == nil || eng.fnUtilityAnswer == nil {
		_ = rt.Close(ctx)
		return nil, errors.New("open_artifacts_sheets_bg.wasm missing required wasm-bindgen exports")
	}
	if startFn := mod.ExportedFunction("__wbindgen_start"); startFn != nil {
		_, _ = startFn.Call(ctx)
	}
	return eng, nil
}

type wasmThrowError struct {
	msg string
}

func (e wasmThrowError) Error() string {
	return "sheets wasm panic: " + e.msg
}

func (e *wasmSheetsEngine) allocStringLocked(s string) (uint32, uint32, error) {
	b := []byte(s)
	if len(b) == 0 {
		res, err := e.fnMalloc.Call(e.ctx, 1, 1)
		if err != nil {
			return 0, 0, err
		}
		return uint32(res[0]), 0, nil
	}
	res, err := e.fnMalloc.Call(e.ctx, uint64(len(b)), 1)
	if err != nil {
		return 0, 0, err
	}
	ptr := uint32(res[0])
	if !e.mod.Memory().Write(ptr, b) {
		return 0, 0, errors.New("failed writing string into sheets wasm memory")
	}
	return ptr, uint32(len(b)), nil
}

func (e *wasmSheetsEngine) takeRetStringLocked(ret []uint64) (string, error) {
	if len(ret) < 2 {
		return "", fmt.Errorf("unexpected wasm return arity %d", len(ret))
	}
	ptr := uint32(ret[0])
	length := uint32(ret[1])
	defer func() {
		if ptr != 0 {
			_, _ = e.fnFree.Call(e.ctx, uint64(ptr), uint64(length), 1)
		}
	}()
	if length == 0 {
		return "", nil
	}
	buf, ok := e.mod.Memory().Read(ptr, length)
	if !ok {
		return "", errors.New("failed reading returned string from sheets wasm memory")
	}
	return string(buf), nil
}

func (e *wasmSheetsEngine) guardCallLocked(fn func() (string, error)) (out string, err error) {
	defer func() {
		if r := recover(); r != nil {
			if wt, ok := r.(wasmThrowError); ok {
				err = wt
			} else {
				err = fmt.Errorf("sheets wasm recovered: %v", r)
			}
		}
	}()
	return fn()
}

func (e *wasmSheetsEngine) NewSession() (uint32, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var ptr uint32
	_, err := e.guardCallLocked(func() (string, error) {
		res, err := e.fnSessionNew.Call(e.ctx)
		if err != nil {
			return "", err
		}
		ptr = uint32(res[0])
		return "", nil
	})
	return ptr, err
}

func (e *wasmSheetsEngine) FreeSession(ptr uint32) {
	if ptr == 0 {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	_, _ = e.guardCallLocked(func() (string, error) {
		if e.fnSessionFree != nil {
			_, _ = e.fnSessionFree.Call(e.ctx, uint64(ptr), 0)
		}
		return "", nil
	})
}

func (e *wasmSheetsEngine) sessionAnswerJSONLocked(sessionPtr uint32, reqJSON string) (string, error) {
	inPtr, inLen, err := e.allocStringLocked(reqJSON)
	if err != nil {
		return "", err
	}
	ret, err := e.fnSessionAnswer.Call(e.ctx, uint64(sessionPtr), uint64(inPtr), uint64(inLen))
	if err != nil {
		return "", err
	}
	return e.takeRetStringLocked(ret)
}

func (e *wasmSheetsEngine) SessionAnswerJSON(sessionPtr uint32, reqJSON string) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.guardCallLocked(func() (string, error) {
		return e.sessionAnswerJSONLocked(sessionPtr, reqJSON)
	})
}

func (e *wasmSheetsEngine) SessionAnswerWithCells(sessionPtr uint32, reqJSON string, take func(bytes []byte, meta string)) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.guardCallLocked(func() (string, error) {
		if e.fnSessionAnswerCells == nil {
			return e.sessionAnswerJSONLocked(sessionPtr, reqJSON)
		}
		inPtr, inLen, err := e.allocStringLocked(reqJSON)
		if err != nil {
			return "", err
		}
		e.activeTake = take
		defer func() { e.activeTake = nil }()
		ret, err := e.fnSessionAnswerCells.Call(e.ctx, uint64(sessionPtr), uint64(inPtr), uint64(inLen), 0)
		if err != nil {
			return "", err
		}
		return e.takeRetStringLocked(ret)
	})
}

func (e *wasmSheetsEngine) UtilityJSON(reqJSON string) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.guardCallLocked(func() (string, error) {
		inPtr, inLen, err := e.allocStringLocked(reqJSON)
		if err != nil {
			return "", err
		}
		ret, err := e.fnUtilityAnswer.Call(e.ctx, uint64(inPtr), uint64(inLen))
		if err != nil {
			return "", err
		}
		return e.takeRetStringLocked(ret)
	})
}

func (e *wasmSheetsEngine) FunctionDescriptionsJSON() (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.guardCallLocked(func() (string, error) {
		if e.fnFunctionDescs == nil {
			return "{}", nil
		}
		ret, err := e.fnFunctionDescs.Call(e.ctx)
		if err != nil {
			return "", err
		}
		return e.takeRetStringLocked(ret)
	})
}
