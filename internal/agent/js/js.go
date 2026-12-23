// Package js runs small CommonJS projects and their tests in goja. The
// code has no filesystem, network, process or timers: the only thing it can
// reach is the map of files it was given.
//
// It's model-written, so it runs in a child process. An endless loop or a
// string doubled until memory runs out takes the child down, not mtop.
package js

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"runtime"
	"strings"
	"time"

	"github.com/dop251/goja"
)

// Arg is the hidden first argument that turns mtop into the child.
const Arg = "_js"

const (
	Limit  = 3 * time.Second
	maxMem = 512 << 20
	exMem  = 3
)

type job struct {
	Files map[string]string // the project as the model left it
	Orig  map[string]string // and as it was handed over
	Test  string
}

type Result struct {
	Pass bool
	Out  string // what a test runner would print
}

// Run tests files. It never returns an error for what the project did;
// an error means the child couldn't be started.
func Run(files, orig map[string]string, test string) (Result, error) {
	exe, err := os.Executable()
	if err != nil {
		return Result{}, err
	}
	in, err := json.Marshal(job{files, orig, test})
	if err != nil {
		return Result{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), Limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, Arg)
	cmd.Stdin = bytes.NewReader(in)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Env = []string{"SYSTEMROOT=" + os.Getenv("SYSTEMROOT")} // nothing of the user's
	err = cmd.Run()
	if ctx.Err() != nil {
		return Result{Out: fmt.Sprintf("tests timed out after %s", Limit)}, nil
	}
	var ex *exec.ExitError
	switch {
	case errors.As(err, &ex) && ex.ExitCode() == exMem:
		return Result{Out: "tests ran out of memory"}, nil
	case errors.As(err, &ex):
		return Result{Out: "tests crashed"}, nil
	case err != nil:
		return Result{}, err
	}
	var r Result
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		return Result{}, err
	}
	return r, nil
}

// Child is the other end of Run.
func Child(r io.Reader, w io.Writer) error {
	var j job
	if err := json.NewDecoder(r).Decode(&j); err != nil {
		return err
	}
	go func() {
		var m runtime.MemStats
		for range time.Tick(20 * time.Millisecond) {
			if runtime.ReadMemStats(&m); m.HeapAlloc > maxMem {
				os.Exit(exMem)
			}
		}
	}()
	return json.NewEncoder(w).Encode(run(j))
}

// console.log goes nowhere: a model's debug print isn't test output.
const prelude = `
const console = { log() {}, error() {}, warn() {}, info() {}, debug() {} };
const structuredClone = v => v === undefined ? v : JSON.parse(JSON.stringify(v));
`

const harness = `
const __show = v => typeof v === 'string' ? JSON.stringify(v)
	: v instanceof Error ? String(v)
	: v && typeof v === 'object' ? JSON.stringify(v) : String(v);
const __same = (a, b) => Object.is(a, b) || (a && b && typeof a === 'object' && typeof b === 'object'
	&& Array.isArray(a) === Array.isArray(b)
	&& Object.keys(a).length === Object.keys(b).length
	&& Object.keys(a).every(k => Object.hasOwn(b, k) && __same(a[k], b[k])));
const eq = (got, want) => { if (!__same(got, want)) throw new Error('expected ' + __show(want) + ', got ' + __show(got)); };
const ok = (v, msg) => { if (!v) throw new Error(msg || 'expected something true, got ' + __show(v)); };
const throws = f => { try { f(); } catch { return; } throw new Error('expected it to throw'); };
`

func run(j job) Result {
	vm := goja.New()
	vm.SetMaxCallStackSize(2000)
	if _, err := vm.RunString(prelude); err != nil {
		return Result{Out: err.Error()}
	}
	mods := map[string]*goja.Object{}

	var load func(from, name string) goja.Value
	exec := func(file, src, extra string) *goja.Object {
		// the wrapper opens on line 1 so line numbers in errors match the file
		f, err := vm.RunScript(file, "(function (module, exports, require, __test) {"+extra+src+"\n})")
		if err != nil {
			panic(vm.NewGoError(err))
		}
		mod := vm.NewObject()
		exp := vm.NewObject()
		mod.Set("exports", exp)
		if extra == "" {
			mods[file] = mod
		}
		req := func(c goja.FunctionCall) goja.Value { return load(file, c.Argument(0).String()) }
		call, _ := goja.AssertFunction(f)
		if _, err := call(exp, mod, exp, vm.ToValue(req), vm.Get("__test")); err != nil {
			delete(mods, file)
			panic(err)
		}
		return mod
	}
	load = func(from, name string) goja.Value {
		if !strings.HasPrefix(name, "./") && !strings.HasPrefix(name, "../") {
			panic(vm.NewTypeError("Cannot find module '%s'", name))
		}
		p := path.Join(path.Dir(from), name)
		for _, f := range []string{p, p + ".js", p + "/index.js", p + ".json"} {
			src, found := j.Files[f]
			if !found {
				continue
			}
			if m := mods[f]; m != nil {
				return m.Get("exports")
			}
			if strings.HasSuffix(f, ".json") {
				src = "module.exports = " + src
			}
			return exec(f, src, "").Get("exports")
		}
		panic(vm.NewTypeError("Cannot find module '%s'", name))
	}

	var out strings.Builder
	pass, fail := 0, 0
	vm.Set("test", func(name string, f goja.Callable) {
		if _, err := f(nil); err != nil {
			fail++
			fmt.Fprintf(&out, "FAIL %s\n     %s\n", name, reason(err))
			return
		}
		pass++
		fmt.Fprintf(&out, "ok   %s\n", name)
	})
	vm.Set("files", j.Files)
	vm.Set("orig", j.Orig)

	err := func() (err error) {
		defer func() {
			if x := recover(); x != nil {
				err = fmt.Errorf("%v", x)
				if e, isErr := x.(error); isErr {
					err = e
				}
			}
		}()
		exec("test.js", j.Test, strings.ReplaceAll(harness, "\n", " "))
		return nil
	}()
	if err != nil {
		fail++
		fmt.Fprintf(&out, "FAIL %s\n", reason(err))
	}
	fmt.Fprintf(&out, "%d passed, %d failed\n", pass, fail)
	return Result{Pass: fail == 0 && pass > 0, Out: out.String()}
}

// reason is the message and the first line of the project it came from.
func reason(err error) string {
	var ex *goja.Exception
	if !errors.As(err, &ex) {
		return strings.TrimPrefix(err.Error(), "GoError: ")
	}
	msg := ex.Value().String()
	msg = strings.TrimPrefix(strings.TrimPrefix(msg, "GoError: "), "Error: ")
	for _, f := range ex.Stack() {
		if s := f.SrcName(); strings.HasSuffix(s, ".js") && s != "test.js" {
			return fmt.Sprintf("%s (%s:%d)", msg, s, f.Position().Line)
		}
	}
	return msg
}
