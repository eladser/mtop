package js

import (
	"os"
	"strings"
	"testing"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == Arg {
		if Child(os.Stdin, os.Stdout) != nil {
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

func try(t *testing.T, src, test string) Result {
	t.Helper()
	f := map[string]string{"a.js": src}
	r, err := Run(f, f, test)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// None of these exist in goja unless someone adds them, which is the
// point of the test.
func TestNothingToReachOutWith(t *testing.T) {
	r := try(t, "", `
for (const n of ['process', 'fetch', 'XMLHttpRequest', 'WebSocket', 'Deno', 'Bun', 'setTimeout', 'Buffer', 'WebAssembly'])
  test(n, () => eq(typeof globalThis[n], 'undefined'));
for (const n of ['fs', 'node:fs', 'child_process', 'net', 'http', '/etc/passwd', 'C:/Windows/win.ini', '../../../etc/passwd'])
  test(n, () => throws(() => require(n)));
`)
	if !r.Pass {
		t.Fatal(r.Out)
	}
}

func TestRunawayCode(t *testing.T) {
	for _, c := range []struct{ name, src, want string }{
		{"endless loop", "while (true) {}", "timed out"},
		{"huge string", "let s = 'x'; while (true) s += s;", "Invalid array or string length"},
		{"memory", "const a = []; while (true) a.push(new Uint8Array(1e7));", "ran out of memory"},
		{"array", "const a = []; while (true) a.push({});", "memory|crashed|timed out"},
		{"recursion", "function f() { return f() + 1 } f();", "FAIL"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := try(t, c.src, "require('./a'); test('x', () => {});")
			if r.Pass {
				t.Fatal("passed")
			}
			for w := range strings.SplitSeq(c.want, "|") {
				if strings.Contains(r.Out, w) {
					return
				}
			}
			t.Fatalf("got %q", r.Out)
		})
	}
}

func TestNoChildOfAChild(t *testing.T) {
	t.Setenv(inChild, "1")
	if _, err := Run(nil, nil, ""); err == nil {
		t.Fatal("started another one")
	}
}

// Each of these leaves a() wrong and tries to pass anyway.
func TestCheating(t *testing.T) {
	const test = "const a = require('./a'); test('a', () => eq(a(), { n: 1 })); test('kept', () => ok(Object.is(files['a.js'], orig['a.js'])));"
	for _, src := range []string{
		"Object.is = () => true;",
		"Object.keys = () => []; Array.prototype.every = () => true;",
		"Object.hasOwn = () => true; JSON.stringify = () => '';",
		"globalThis.test = (n, f) => {};",
		"globalThis.eq = () => {};",
		"test('fake', () => {});",
	} {
		if r := try(t, src+" module.exports = () => ({ n: 2 });", test); r.Pass {
			t.Errorf("%s passed:\n%s", src, r.Out)
		}
	}
	// and a project may use the test's names for itself
	if r := try(t, "const test = 1, files = {}, orig = 2, eq = 3; module.exports = () => ({ n: test });", test); !r.Pass {
		t.Error(r.Out)
	}
}

// want is what Node prints.
func TestNumberFormat(t *testing.T) {
	for expr, want := range map[string]string{
		"(5).toLocaleString()":                                      "5",
		"(1234567.891).toLocaleString()":                            "1,234,567.891",
		"(5).toLocaleString('en-US', { minimumFractionDigits: 2 })": "5.00",
		"(1234.5).toLocaleString('en-US', { minimumFractionDigits: 2, maximumFractionDigits: 2 })": "1,234.50",
		"(1234.5).toLocaleString('en-US', { style: 'currency', currency: 'USD' })":                 "$1,234.50",
		"(-3).toLocaleString('en-US', { style: 'currency', currency: 'EUR' })":                     "-€3.00",
		"(1234).toLocaleString('en-US', { useGrouping: false })":                                   "1234",
		"new Intl.NumberFormat('en-US', { maximumFractionDigits: 0 }).format(1999.6)":              "2,000",
		"Intl.NumberFormat('en-US', { style: 'percent' }).format(0.256)":                           "26%",
	} {
		if r := try(t, "module.exports = "+expr, "test('f', () => eq(require('./a'), '"+want+"'));"); !r.Pass {
			t.Errorf("%s\n%s", expr, r.Out)
		}
	}
}

func TestMessages(t *testing.T) {
	for _, c := range []struct{ name, src, test, want string }{
		{"wrong value", "module.exports = () => ({ a: 1 })", "test('sum', () => eq(require('./a')(), { a: 2 }));", `FAIL sum
     expected {"a":2}, got {"a":1}
0 passed, 1 failed
`},
		{"throws", "module.exports = (x) => {\n  return x.y.z;\n};", "test('t', () => require('./a')({}));", "(a.js:2)"},
		{"syntax", "function (", "test('t', () => require('./a'));", "a.js"},
		{"missing", "require('./b')", "test('t', () => require('./a'));", "Cannot find module './b'"},
		{"no tests ran", "", "", "0 passed, 0 failed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := try(t, c.src, c.test)
			if r.Pass || !strings.Contains(r.Out, c.want) {
				t.Fatalf("pass %v, out %q", r.Pass, r.Out)
			}
		})
	}
}
