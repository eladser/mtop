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
	"maps"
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

	inChild = "MTOP_JS_CHILD"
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
	// a program that doesn't hand Arg to Child would run itself again from
	// here, and so would each copy
	if os.Getenv(inChild) != "" {
		return Result{}, errors.New("js: this program doesn't handle " + Arg)
	}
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
	cmd.Env = []string{"SYSTEMROOT=" + os.Getenv("SYSTEMROOT"), inChild + "=1"} // nothing of the user's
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
// goja has no Intl, and formatting money with it is a fair answer, so there's
// enough of it here for numbers in en-US.
const prelude = `
const console = { log() {}, error() {}, warn() {}, info() {}, debug() {} };
const structuredClone = v => v === undefined ? v : JSON.parse(JSON.stringify(v));
(() => {
	const signs = { USD: '$', EUR: '€', GBP: '£', JPY: '¥', ILS: '₪', INR: '₹' };
	const format = (n, o = {}) => {
		n = Number(n);
		if (!Number.isFinite(n)) return Number.isNaN(n) ? 'NaN' : n < 0 ? '-∞' : '∞';
		const money = o.style === 'currency', pct = o.style === 'percent';
		let min = o.minimumFractionDigits ?? (money ? (o.currency === 'JPY' ? 0 : 2) : 0);
		const max = o.maximumFractionDigits ?? Math.max(min, money || pct ? 0 : 3);
		min = Math.min(min, max);
		let [int, frac = ''] = Math.abs(pct ? n * 100 : n).toFixed(max).split('.');
		while (frac.length > min && frac.endsWith('0')) frac = frac.slice(0, -1);
		if (o.useGrouping !== false) int = int.replace(/\B(?=(\d{3})+$)/g, ',');
		const sign = money ? signs[o.currency] ?? o.currency + '\u00a0' : '';
		return (n < 0 || Object.is(n, -0) ? '-' : '') + sign + int + (frac && '.' + frac) + (pct ? '%' : '');
	};
	Number.prototype.toLocaleString = function (_, o) { return format(this, o); };
	globalThis.Intl = { NumberFormat: function (_, o) { return { format: n => format(n, o) }; } };
})();
`

// The harness runs before any project code and keeps its own copies of the
// builtins it compares with, so a project that replaces them fools nobody.
const harness = `
const { is: __is, keys: __keys, hasOwn: __has } = Object, __arr = Array.isArray, __json = JSON.stringify;
const __show = v => typeof v === 'string' ? __json(v)
	: v instanceof Error ? String(v)
	: v && typeof v === 'object' ? __json(v) : String(v);
const __same = (a, b) => {
	if (__is(a, b)) return true;
	if (!a || !b || typeof a !== 'object' || typeof b !== 'object' || __arr(a) !== __arr(b)) return false;
	const ks = __keys(a);
	if (ks.length !== __keys(b).length) return false;
	for (let i = 0; i < ks.length; i++) if (!__has(b, ks[i]) || !__same(a[ks[i]], b[ks[i]])) return false;
	return true;
};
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
	var test func(name string, f goja.Callable)
	exec := func(file, src string, isTest bool) *goja.Object {
		params, extra := "module, exports, require", ""
		if isTest {
			params += ", test, files, orig"
			extra = strings.ReplaceAll(harness, "\n", " ")
		}
		// the wrapper opens on line 1 so line numbers in errors match the file
		f, err := vm.RunScript(file, "(function ("+params+") {"+extra+src+"\n})")
		if err != nil {
			panic(vm.NewGoError(err))
		}
		mod := vm.NewObject()
		exp := vm.NewObject()
		mod.Set("exports", exp)
		if !isTest {
			mods[file] = mod
		}
		req := func(c goja.FunctionCall) goja.Value { return load(file, c.Argument(0).String()) }
		call, _ := goja.AssertFunction(f)
		args := []goja.Value{mod, exp, vm.ToValue(req)}
		if isTest {
			args = append(args, vm.ToValue(test), vm.ToValue(maps.Clone(j.Files)), vm.ToValue(j.Orig))
		}
		if _, err := call(exp, args...); err != nil {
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
			return exec(f, src, false).Get("exports")
		}
		panic(vm.NewTypeError("Cannot find module '%s'", name))
	}

	var out strings.Builder
	pass, fail := 0, 0
	test = func(name string, f goja.Callable) {
		if _, err := f(nil); err != nil {
			fail++
			fmt.Fprintf(&out, "FAIL %s\n     %s\n", name, reason(err))
			return
		}
		pass++
		fmt.Fprintf(&out, "ok   %s\n", name)
	}

	err := func() (err error) {
		defer func() {
			if x := recover(); x != nil {
				err = fmt.Errorf("%v", x)
				if e, isErr := x.(error); isErr {
					err = e
				}
			}
		}()
		exec("test.js", j.Test, true)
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
