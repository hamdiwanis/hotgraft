package build

import (
	"slices"
	"testing"
)

func TestCCode(t *testing.T) {
	const src = "package p\n\n// int f(void);\nimport \"C\"\n\n// F calls C.\nfunc F() int { return int(C.f()) }\n"
	of := func(src, c string) string {
		t.Helper()
		hash, exports, err := cCode([]string{"/p/a.go"}, map[string][]byte{"/p/a.go": []byte(src)}, map[string][]byte{"/p/f.c": []byte(c)})
		if err != nil || hash == "" || exports {
			t.Fatalf("%q, %v, %v", hash, exports, err)
		}
		return hash
	}
	was := of(src, "int f(void) { return 1; }")
	for _, tc := range []struct {
		name, src, c string
		same         bool
	}{
		{"Go code", "package p\n\n\n// int f(void);\nimport \"C\"\n\n// F is another.\nfunc F() int { return 2 * int(C.f()) }\n", "int f(void) { return 1; }", true},
		{"comment", "package p\n\n// long f(void);\nimport \"C\"\n\nfunc F() int { return int(C.f()) }\n", "int f(void) { return 1; }", false},
		{"in a group", "package p\n\nimport (\n\t\"os\"\n\n\t// int f(void);\n\t\"C\"\n)\n\nvar _ = os.Args\n", "int f(void) { return 1; }", true},
		{"C file", src, "int f(void) { return 2; }", false},
	} {
		if same := of(tc.src, tc.c) == was; same != tc.same {
			t.Errorf("%s: the same C code: %v, want %v", tc.name, same, tc.same)
		}
	}
	if _, exports, err := cCode([]string{"a.go"}, map[string][]byte{"a.go": []byte("package p\n\nimport \"C\"\n\n//export goF\nfunc goF() {}\n")}, nil); err != nil || !exports {
		t.Errorf("//export was not found (%v)", err)
	}
}

func TestIsC(t *testing.T) {
	names := []string{"a.c", "a.h", "a.cpp", "a.s", "a.go", "_a.c", ".a.h", "a.txt", "c"}
	got := slices.DeleteFunc(slices.Clone(names), func(n string) bool { return !IsC(n) })
	if want := names[:4]; !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
}
