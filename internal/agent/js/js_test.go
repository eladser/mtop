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
		{"memory", "const a = []; while (true) a.push('x'.repeat(1e6) + a.length);", "ran out of memory"},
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
