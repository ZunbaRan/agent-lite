package uilab

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dop251/goja"
)

const (
	// ScriptTimeout is the hard wall-clock budget for a single <Script> evaluation.
	ScriptTimeout = 25 * time.Millisecond
	// maxScriptCacheEntries bounds the global (scriptHash, inputsHash) memo cache.
	maxScriptCacheEntries = 256
	// maxProgramCacheEntries bounds compiled *goja.Program objects by scriptHash.
	maxProgramCacheEntries = 128
)

// ErrScriptTimeout is reported when a <Script> exceeds ScriptTimeout (25ms).
var ErrScriptTimeout = errors.New("script execution timed out (25ms limit)")

// ScriptInput holds a single variable injected into the Goja sandbox scope.
type ScriptInput struct {
	Name string
	Val  Value
}

// ScriptOutput holds the immutable scalar and array bindings produced by <Script>.
type ScriptOutput struct {
	Scalars map[string]float64
	Arrays  map[string][]float64
}

type scriptCacheKey struct {
	scriptHash string
	inputsHash string
}

type scriptCacheEntry struct {
	out ScriptOutput
	err error
}

var (
	progCacheMu sync.RWMutex
	progCache   = make(map[string]*goja.Program, 32)
	progOrder   []string

	evalCacheMu sync.RWMutex
	evalCache   = make(map[scriptCacheKey]scriptCacheEntry, 64)
	evalOrder   []scriptCacheKey
)

// HashScriptSource computes a stable SHA-256 hex digest of JS source code.
func HashScriptSource(code string) string {
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:16])
}

// HashScriptInputs computes a deterministic digest over sorted ScriptInputs.
func HashScriptInputs(inputs []ScriptInput) string {
	sorted := make([]ScriptInput, len(inputs))
	copy(sorted, inputs)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })

	h := sha256.New()
	var buf [8]byte
	for _, in := range sorted {
		_, _ = h.Write([]byte(in.Name))
		_, _ = h.Write([]byte{0, byte(in.Val.Kind)})
		switch in.Val.Kind {
		case KindNumber:
			binary.LittleEndian.PutUint64(buf[:], math.Float64bits(in.Val.Num))
			_, _ = h.Write(buf[:])
		case KindBool:
			if in.Val.Bool {
				_, _ = h.Write([]byte{1})
			} else {
				_, _ = h.Write([]byte{0})
			}
		case KindString:
			_, _ = h.Write([]byte(in.Val.Str))
		}
		_, _ = h.Write([]byte{0xff})
	}
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:16])
}

// EvalScript executes code inside a locked-down Goja VM with a strict 25ms
// watchdog, injecting inputs into scope and caching results on (scriptHash, inputsHash).
func EvalScript(code string, inputs []ScriptInput) (ScriptOutput, error) {
	trimmed := strings.TrimSpace(code)
	if trimmed == "" {
		return ScriptOutput{}, nil
	}
	sHash := HashScriptSource(trimmed)
	iHash := HashScriptInputs(inputs)
	key := scriptCacheKey{scriptHash: sHash, inputsHash: iHash}

	evalCacheMu.RLock()
	cached, ok := evalCache[key]
	evalCacheMu.RUnlock()
	if ok {
		return cloneScriptOutput(cached.out), cached.err
	}

	prog, compileErr := getOrCompileScriptProgram(sHash, trimmed)
	if compileErr != nil {
		storeScriptCache(key, ScriptOutput{}, compileErr)
		return ScriptOutput{}, compileErr
	}

	out, runErr := runSandboxedProgram(prog, inputs)
	// Cache deterministic outputs and syntax/runtime errors (skip caching transient interrupts?
	// Actually deterministic infinite loops also match (scriptHash, inputsHash), but re-testing
	// timeout directly in tests may run fresh or same inputs; caching only non-timeout or caching
	// all? Let's NOT cache timeouts so watchdog tests calling EvalScript repeatedly always exercise
	// the watchdog cleanly, while normal evaluations hit the cache!)
	if !errors.Is(runErr, ErrScriptTimeout) {
		storeScriptCache(key, out, runErr)
	}
	return cloneScriptOutput(out), runErr
}

func getOrCompileScriptProgram(scriptHash, code string) (*goja.Program, error) {
	progCacheMu.RLock()
	prog, ok := progCache[scriptHash]
	progCacheMu.RUnlock()
	if ok {
		return prog, nil
	}

	// Trailing newline ensures a trailing // comment cannot swallow `})()`.
	wrapped := "(function() {\n\"use strict\";\n" + code + "\n})()"
	compiled, err := goja.Compile("lab_script.js", wrapped, false)
	if err != nil {
		// Fallback: if author wrote a bare object expression `{ ySeries: [1,2], energy: 3 }`
		// that failed statement parsing due to labels/commas, try parenthesizing as expression.
		exprWrapped := "(function() {\n\"use strict\";\nreturn (\n" + code + "\n);\n})()"
		if altProg, altErr := goja.Compile("lab_script.js", exprWrapped, false); altErr == nil {
			compiled = altProg
			err = nil
		}
	}
	if err != nil {
		return nil, fmt.Errorf("script syntax error: %w", err)
	}

	progCacheMu.Lock()
	if len(progCache) >= maxProgramCacheEntries && len(progOrder) > 0 {
		oldest := progOrder[0]
		progOrder = progOrder[1:]
		delete(progCache, oldest)
	}
	if _, exists := progCache[scriptHash]; !exists {
		progCache[scriptHash] = compiled
		progOrder = append(progOrder, scriptHash)
	}
	progCacheMu.Unlock()
	return compiled, nil
}

func storeScriptCache(key scriptCacheKey, out ScriptOutput, err error) {
	cloned := cloneScriptOutput(out)
	evalCacheMu.Lock()
	defer evalCacheMu.Unlock()
	if _, exists := evalCache[key]; !exists {
		if len(evalCache) >= maxScriptCacheEntries && len(evalOrder) > 0 {
			oldest := evalOrder[0]
			evalOrder = evalOrder[1:]
			delete(evalCache, oldest)
		}
		evalOrder = append(evalOrder, key)
	}
	evalCache[key] = scriptCacheEntry{out: cloned, err: err}
}

func cloneScriptOutput(in ScriptOutput) ScriptOutput {
	if len(in.Scalars) == 0 && len(in.Arrays) == 0 {
		return ScriptOutput{}
	}
	out := ScriptOutput{}
	if len(in.Scalars) > 0 {
		out.Scalars = make(map[string]float64, len(in.Scalars))
		for k, v := range in.Scalars {
			out.Scalars[k] = v
		}
	}
	if len(in.Arrays) > 0 {
		out.Arrays = make(map[string][]float64, len(in.Arrays))
		for k, arr := range in.Arrays {
			cp := make([]float64, len(arr))
			copy(cp, arr)
			out.Arrays[k] = cp
		}
	}
	return out
}

func runSandboxedProgram(prog *goja.Program, inputs []ScriptInput) (ScriptOutput, error) {
	vm := goja.New()
	vm.SetMaxCallStackSize(256)

	if err := lockdownScriptGlobals(vm); err != nil {
		return ScriptOutput{}, fmt.Errorf("script sandbox init: %w", err)
	}

	// Convenience math constants (overridden if user defines controls with same names).
	_ = vm.Set("pi", math.Pi)
	_ = vm.Set("tau", 2*math.Pi)

	paramsObj := vm.NewObject()
	outputsObj := vm.NewObject()
	for _, in := range inputs {
		if in.Name == "" {
			continue
		}
		var jsVal any
		switch in.Val.Kind {
		case KindNumber:
			jsVal = in.Val.Num
		case KindBool:
			jsVal = in.Val.Bool
		case KindString:
			jsVal = in.Val.Str
		}
		_ = paramsObj.Set(in.Name, jsVal)
		if isValidJSIdent(in.Name) && !isProtectedGlobal(in.Name) {
			_ = vm.Set(in.Name, jsVal)
		}
	}
	_ = vm.Set("params", paramsObj)
	_ = vm.Set("inputs", paramsObj)
	_ = vm.Set("outputs", outputsObj)
	_ = vm.Set("output", outputsObj)

	var timedOut atomic.Bool
	watchdog := time.AfterFunc(ScriptTimeout, func() {
		timedOut.Store(true)
		vm.Interrupt("timeout")
	})
	defer watchdog.Stop()

	val, runErr := vm.RunProgram(prog)
	if timedOut.Load() {
		return ScriptOutput{}, ErrScriptTimeout
	}
	if runErr != nil {
		var intr *goja.InterruptedError
		if errors.As(runErr, &intr) {
			return ScriptOutput{}, ErrScriptTimeout
		}
		return ScriptOutput{}, fmt.Errorf("script error: %w", runErr)
	}

	out := ScriptOutput{
		Scalars: make(map[string]float64),
		Arrays:  make(map[string][]float64),
	}
	var harvestErr error
	func() {
		defer func() {
			if rec := recover(); rec != nil {
				if timedOut.Load() {
					harvestErr = ErrScriptTimeout
				} else {
					harvestErr = fmt.Errorf("script harvest error: %v", rec)
				}
			}
		}()
		harvestJSObject(vm, outputsObj, &out)
		if val != nil && !goja.IsUndefined(val) && !goja.IsNull(val) {
			if retObj, ok := val.(*goja.Object); ok {
				harvestJSObject(vm, retObj, &out)
			}
		}
	}()
	if timedOut.Load() || errors.Is(harvestErr, ErrScriptTimeout) {
		return ScriptOutput{}, ErrScriptTimeout
	}
	if harvestErr != nil {
		return ScriptOutput{}, harvestErr
	}
	return out, nil
}

func lockdownScriptGlobals(vm *goja.Runtime) error {
	deny := func(goja.FunctionCall) goja.Value {
		panic(vm.NewTypeError("dynamic code execution (eval/Function) is disabled in uilab <Script> sandbox"))
	}
	if err := vm.Set("__blockedExec", deny); err != nil {
		return err
	}
	const preamble = `(function() {
		var deny = globalThis.__blockedExec;
		var ctors = [
			Function,
			(async function(){}).constructor,
			(function*(){}).constructor
		];
		for (var i = 0; i < ctors.length; i++) {
			var C = ctors[i];
			if (C && C.prototype) {
				try {
					Object.defineProperty(C.prototype, "constructor", {
						value: deny,
						writable: false,
						configurable: false
					});
				} catch (_) {}
			}
		}
		try {
			Object.defineProperty(globalThis, "eval", {
				value: deny,
				writable: false,
				configurable: false
			});
		} catch (_) {}
		try {
			Object.defineProperty(globalThis, "Function", {
				value: deny,
				writable: false,
				configurable: false
			});
		} catch (_) {}
		var hidden = [
			"fetch", "XMLHttpRequest", "WebSocket", "process", "require",
			"fs", "child_process", "Deno", "Bun", "setTimeout", "setInterval",
			"clearTimeout", "clearInterval", "window", "document"
		];
		for (var j = 0; j < hidden.length; j++) {
			try {
				Object.defineProperty(globalThis, hidden[j], {
					value: undefined,
					writable: false,
					configurable: false
				});
			} catch (_) {}
		}
		delete globalThis.__blockedExec;
	})();`
	_, err := vm.RunString(preamble)
	return err
}

func harvestJSObject(vm *goja.Runtime, obj *goja.Object, out *ScriptOutput) {
	if obj == nil {
		return
	}
	for _, key := range obj.Keys() {
		if key == "" {
			continue
		}
		prop := obj.Get(key)
		if prop == nil || goja.IsUndefined(prop) || goja.IsNull(prop) {
			continue
		}
		if propObj, isObj := prop.(*goja.Object); isObj {
			// Check for Array or TypedArray (Float64Array, Float32Array, etc.) via numeric length.
			lenVal := propObj.Get("length")
			if lenVal != nil && !goja.IsUndefined(lenVal) && !goja.IsNull(lenVal) {
				n := int(lenVal.ToInteger())
				if n >= 0 {
					if n > MaxScriptArrayLen {
						n = MaxScriptArrayLen
					}
					arr := make([]float64, n)
					for idx := 0; idx < n; idx++ {
						elem := propObj.Get(itoaFast(idx))
						if elem == nil || goja.IsUndefined(elem) || goja.IsNull(elem) {
							arr[idx] = math.NaN()
						} else {
							arr[idx] = elem.ToFloat()
						}
					}
					out.Arrays[key] = arr
				}
			}
			continue
		}
		switch ex := prop.Export().(type) {
		case int64:
			out.Scalars[key] = float64(ex)
		case float64:
			out.Scalars[key] = ex
		case bool:
			if ex {
				out.Scalars[key] = 1
			} else {
				out.Scalars[key] = 0
			}
		default:
			_ = vm
		}
	}
}

func isValidJSIdent(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if i == 0 {
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' || c == '$') {
				return false
			}
		} else {
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '$') {
				return false
			}
		}
	}
	return true
}

func isProtectedGlobal(s string) bool {
	switch s {
	case "Object", "Array", "Math", "Number", "String", "Boolean", "JSON",
		"eval", "Function", "globalThis", "params", "inputs", "outputs", "output",
		"undefined", "NaN", "Infinity":
		return true
	default:
		return false
	}
}

func itoaFast(i int) string {
	const small = "0123456789"
	if i >= 0 && i < 10 {
		return small[i : i+1]
	}
	var buf [20]byte
	pos := len(buf)
	v := i
	for v > 0 {
		pos--
		buf[pos] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[pos:])
}
