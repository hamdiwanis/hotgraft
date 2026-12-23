package diff

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// A declaration that is removed by one save and comes back with a later one
// meets what the process still has of it.
func TestGone(t *testing.T) {
	const head = "package main\n\nfunc main() { println(show()) }\n\n"
	const none = "func show() int { return 7 }\n"
	for _, tc := range []struct {
		name         string
		first, third string
		changed      string
		added        string
		warning      string
	}{
		{"function with another body",
			"func show() int { return limit() }\n\nfunc limit() int { return 5 }\n",
			"func show() int { return limit() }\n\nfunc limit() int { return 50 }\n",
			"main.limit main.show", "", ""},
		{"function with the same body",
			"func show() int { return limit() }\n\nfunc limit() int { return 5 }\n",
			"func show() int { return limit() }\n\nfunc limit() int { return 5 }\n",
			"main.show", "", ""},
		{"function whose closure changed",
			"func show() int { return limit() }\n\nfunc limit() int { f := func() int { return 5 }; return f() }\n",
			"func show() int { return limit() }\n\nfunc limit() int { f := func() int { return 6 }; return f() }\n",
			"main.limit main.show", "", ""},
		{"method",
			"type T struct{ a int }\n\nfunc (t *T) get() int { return t.a }\n\nfunc show() int { return (&T{1}).get() }\n",
			"type T struct{ a int }\n\nfunc (t *T) get() int { return -t.a }\n\nfunc show() int { return (&T{1}).get() }\n",
			"main.(*T).get main.show", "", ""},
		{"generic function",
			"func show() int { return first([]int{1}) }\n\nfunc first[E any](s []E) E { return s[0] }\n",
			"func show() int { return first([]int{1}) }\n\nfunc first[E any](s []E) E { return s[len(s)-1] }\n",
			"main.first[go.shape.int] main.show", "", ""},
		{"new function",
			"func show() int { return 1 }\n",
			"func show() int { return limit() }\n\nfunc limit() int { return 5 }\n",
			"main.show", "main.limit", ""},
		{"variable",
			"var limit int\n\nfunc show() int { limit++; return limit }\n",
			"var limit int\n\nfunc show() int { limit += 2; return limit }\n",
			"main.show", "", ""},
		{"variable with another type",
			"var limit int\n\nfunc show() int { limit++; return limit }\n",
			"var limit [3]int\n\nfunc show() int { limit[2]++; return limit[2] }\n",
			"main.show", "", "global changed type (not supported): main.limit"},
		{"variable with another value",
			"var limit = 5\n\nfunc show() int { limit++; return limit }\n",
			"var limit = 6\n\nfunc show() int { limit++; return limit }\n",
			"main.show", "", "initial value changed (it only applies at startup): main.limit"},
		{"function that became a variable",
			"func show() int { return limit() }\n\nfunc limit() int { return 5 }\n",
			"var limit int\n\nfunc show() int { limit++; return limit }\n",
			"main.show", "", "function became a variable (not supported): main.limit"},
		{"variable that became a function",
			"var limit int\n\nfunc show() int { limit++; return limit }\n",
			"func show() int { return limit() }\n\nfunc limit() int { return 5 }\n",
			"main.show", "", "variable became a function (not supported): main.limit"},
		{"type with other fields",
			"type T struct{ a int }\n\nvar sink any\n\nfunc show() int { sink = T{1}; return 1 }\n",
			"type T struct{ s string }\n\nvar sink any\n\nfunc show() int { sink = T{\"x\"}; return 1 }\n",
			"main.show", "", "type changed (not supported): main.T"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			second := none
			if strings.Contains(tc.first, "sink") {
				second = "var sink any\n\n" + none
			}
			a := compile(t, dir, "a", head+tc.first)
			b := compile(t, dir, "b", head+second)
			c := compile(t, dir, "c", head+tc.third)
			res, err := Objects(a, b, "main")
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Warnings) > 0 {
				t.Fatalf("removing it: %v", res.Warnings)
			}
			// hgo patch keeps it in a file.
			data, err := json.Marshal(res.Gone)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(data, &b.Gone); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(b.Gone, res.Gone) {
				t.Errorf("Gone changed in JSON: %v, %v", res.Gone, b.Gone)
			}
			res, err = Objects(b, c, "main")
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(res.Changed, " "); got != tc.changed {
				t.Errorf("changed %q, want %q", got, tc.changed)
			}
			if got := strings.Join(res.Added, " "); got != tc.added {
				t.Errorf("added %q, want %q", got, tc.added)
			}
			if got := strings.Join(res.Warnings, "; "); got != tc.warning {
				t.Errorf("warnings %q, want %q", got, tc.warning)
			}
			if _, ok := res.Gone["main.limit"]; ok {
				t.Errorf("main.limit is back, but still in Gone: %v", res.Gone)
			}
			// A save in between does not lose it.
			mid, err := Objects(b, b, "main")
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(mid.Gone, b.Gone) || len(mid.Changed)+len(mid.Warnings) > 0 {
				t.Errorf("a save without changes: %+v, want Gone %v", mid, b.Gone)
			}
		})
	}
}

// One save can do both.
func TestKindChange(t *testing.T) {
	const f = "package main\n\nfunc main() { println(limit()) }\n\nfunc limit() int { return 5 }\n"
	const v = "package main\n\nfunc main() { println(limit) }\n\nvar limit int\n"
	dir := t.TempDir()
	fo, vo := compile(t, dir, "f", f), compile(t, dir, "v", v)
	for _, tc := range []struct {
		a, b Object
		want string
	}{
		{fo, vo, "function became a variable (not supported): main.limit"},
		{vo, fo, "variable became a function (not supported): main.limit"},
	} {
		res, err := Objects(tc.a, tc.b, "main")
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(res.Warnings, []string{tc.want}) {
			t.Errorf("warnings %q, want %q", res.Warnings, tc.want)
		}
	}
}

// The first variable with an initial value gives the package an init function
// that does nothing: no reason to restart.
func TestEmptyInit(t *testing.T) {
	const before = "package main\n\nfunc main() { println(show()) }\n\nfunc show() int { return 1 }\n"
	res := objects(t, "main", before, strings.Replace(before, "return 1 }", "limit++; return limit }\n\nvar limit = 5", 1))
	if len(res.Warnings) > 0 || !slices.Equal(res.Changed, []string{"main.show"}) {
		t.Errorf("a static value: warnings %q, changed %q", res.Warnings, res.Changed)
	}
	res = objects(t, "main", before, strings.Replace(before, "return 1 }", "limit++; return limit }\n\nvar limit = show2()\n\nfunc show2() int { return 5 }", 1))
	if len(res.Warnings) == 0 {
		t.Error("a value that init computes: no warning")
	}
}
