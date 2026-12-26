//go:build e2e

package e2e

import (
	"cmp"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestStructFieldsLibraries changes the fields of a type that a library has
// noted something about, twice.
func TestStructFieldsLibraries(t *testing.T) {
	files := map[string]string{}
	for _, name := range []string{"go.mod", "go.sum"} {
		b, err := os.ReadFile(filepath.Join(root, "e2e", "testdata", "caches", name))
		if err != nil {
			t.Fatal(err)
		}
		files[name] = strings.ReplaceAll(string(b), "\r\n", "\n")
	}
	const fields = "\tA string `json:\"a\" db:\"a\" yaml:\"a\" validate:\"required\"`\n\tB int `json:\"b\" db:\"b\" yaml:\"b\" validate:\"min=1\"`\n"
	const added = "\tC string `json:\"c\" db:\"c\" yaml:\"c\"`\n"
	const more = "type O struct {\n\tN int `json:\"n\" db:\"n\" yaml:\"id\"`\n\tT *T `json:\"t\" db:\"t\" yaml:\"t\" validate:\"required\"`\n}\n\n"
	for _, tc := range []struct {
		name, imports, use string
		pages              [3]string // with A and B, with C in front too, and with C behind
	}{
		{"gob", "\t\"bytes\"\n\t\"encoding/gob\"\n\t\"reflect\"", `
// These are in use all the time, and know another type.
var stream bytes.Buffer
var enc, dec = gob.NewEncoder(&stream), gob.NewDecoder(&stream)

type other struct {
	X, Y int
	In   []struct{ Z string }
}

func use() string {
	var b bytes.Buffer
	var o O
	err := gob.NewEncoder(&b).Encode(O{1, &T{A: "x", B: 7}})
	if err == nil {
		err = gob.NewDecoder(&b).Decode(&o)
	}
	if err != nil {
		return err.Error()
	}
	in, out := other{X: 1, Y: 2}, other{}
	in.In = append(in.In, struct{ Z string }{"z"})
	if reflect.TypeFor[T]().NumField() == 2 {
		if err = enc.Encode(in); err == nil {
			err = dec.Decode(&out)
		}
	} else {
		// This one is new to the stream, and has one in it that isn't.
		var o struct{ In other }
		if err = enc.Encode(struct{ In other }{in}); err == nil {
			err = dec.Decode(&o)
		}
		out = o.In
	}
	return fmt.Sprintf("%d %+v %v %v", o.N, *o.T, out, err)
}
`, [3]string{`1 {A:x B:7} {1 2 [{z}]} <nil>`, `1 {C: A:x B:7} {1 2 [{z}]} <nil>`, `1 {A:x B:7 C:} {1 2 [{z}]} <nil>`}},
		{"yaml", "\t\"gopkg.in/yaml.v3\"", `
func use() string {
	b, _ := yaml.Marshal(O{1, &T{A: "x", B: 7}})
	var o O
	err := yaml.Unmarshal([]byte("{id: 2, t: {a: y, b: 8}}"), &o)
	return fmt.Sprintf("%q %+v %v", b, *o.T, err)
}
`, [3]string{`"id: 1\nt:\n    a: x\n    b: 7\n" {A:y B:8} <nil>`, `"id: 1\nt:\n    c: \"\"\n    a: x\n    b: 7\n" {C: A:y B:8} <nil>`,
			`"id: 1\nt:\n    a: x\n    b: 7\n    c: \"\"\n" {A:y B:8 C:} <nil>`}},
		{"validator", "\t\"github.com/go-playground/validator/v10\"", `
var v = validator.New()

func use() string {
	return fmt.Sprint(v.Struct(O{1, &T{A: "x", B: 7}}), " ", v.Struct(O{1, &T{A: "x"}}))
}
`, [3]string{`<nil> Key: 'O.T.B' Error:Field validation for 'B' failed on the 'min' tag`, "", ""}},
		{"gin", "\t\"net/http/httptest\"\n\t\"strings\"\n\t\"github.com/gin-gonic/gin\"", `
var engine = func() *gin.Engine {
	gin.SetMode(gin.ReleaseMode)
	e := gin.New()
	e.POST("/t", post)
	return e
}()

func post(c *gin.Context) {
	var o O
	if err := c.ShouldBindJSON(&o); err != nil {
		c.String(400, err.Error())
		return
	}
	c.JSON(200, o)
}

func use() string {
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, httptest.NewRequest("POST", "/t", strings.NewReader("{\"n\":1,\"t\":{\"a\":\"x\",\"b\":7}}")))
	return w.Body.String()
}
`, [3]string{`{"n":1,"t":{"a":"x","b":7}}`, `{"n":1,"t":{"c":"","a":"x","b":7}}`, `{"n":1,"t":{"a":"x","b":7,"c":""}}`}},
		{"sqlx", "\t\"github.com/jmoiron/sqlx\"", `
func use() string {
	q, args, err := sqlx.Named("select :n, :t.a, :t.b", O{1, &T{A: "x", B: 7}})
	return fmt.Sprint(q, args, err)
}
`, [3]string{`select ?, ?, ?[1 x 7] <nil>`, "", ""}},
		// Before v0.11, nothing in it says which type a decoder is for.
		{"go-json", "\t\"github.com/goccy/go-json\"", `
func use() string {
	var o O
	err := json.Unmarshal([]byte("{\"n\":1,\"t\":{\"a\":\"x\",\"b\":7}}"), &o)
	return fmt.Sprintf("%d %+v %v", o.N, *o.T, err)
}
`, [3]string{`1 {A:x B:7} <nil>`, `1 {C: A:x B:7} <nil>`, `1 {A:x B:7 C:} <nil>`}},
		{"go-json, encoding", "\t\"github.com/goccy/go-json\"", `
func use() string {
	b, err := json.Marshal(O{1, &T{A: "x", B: 7}})
	return fmt.Sprint(string(b), err)
}
`, [3]string{`{"n":1,"t":{"a":"x","b":7}}<nil>`, `{"n":1,"t":{"c":"","a":"x","b":7}}<nil>`, `{"n":1,"t":{"a":"x","b":7,"c":""}}<nil>`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prog := func(fields string) map[string]string {
				return map[string]string{"go.mod": files["go.mod"], "go.sum": files["go.sum"],
					"main.go": serve(tc.imports, "use(), use() == use()", "type T struct {\n"+fields+"}\n\n"+more+tc.use)}
			}
			for i := range tc.pages {
				tc.pages[i] = cmp.Or(tc.pages[i], tc.pages[0])
			}
			for i := range tc.pages {
				tc.pages[i] += " true"
			}
			s := startFlags(t, prog(fields), structFields)
			if got := s.Body("/"); got != tc.pages[0]+"\n" {
				t.Fatalf("the page is %q", got)
			}
			step(t, s, "in front", map[string]string{"main.go": prog(added + fields)["main.go"]}, Patched, tc.pages[1])
			step(t, s, "behind", map[string]string{"main.go": prog(fields + added)["main.go"]}, Patched, tc.pages[2])
			step(t, s, "gone", map[string]string{"main.go": prog(fields)["main.go"]}, Patched, tc.pages[0])
		})
	}
}

// TestBeforeTypeChange has a program that empties its own caches.
func TestBeforeTypeChange(t *testing.T) {
	const module = "github.com/hamdiwanis/hotgraft"
	prog := func(fields, hooks string) map[string]string {
		return map[string]string{
			"go.mod": "module example.com/app\n\ngo 1.25\n\nrequire " + module + " v0.0.0\n\nreplace " + module + " => " + filepath.ToSlash(root) + "\n",
			"main.go": serve("\t\"reflect\"\n\t\"sync\"\n\t\"time\"\n\n\t\""+module+"/reload\"", "use(), use() == use()", "type T struct {\n"+fields+`}

var (
	mu     sync.Mutex
	values = map[string]*T{}
	noted  = map[reflect.Type]int{}
	pause  time.Duration
)

func use() string {
	mu.Lock()
	defer mu.Unlock()
	if values["a"] == nil {
		values["a"] = &T{A: "x"}
	}
	typ := reflect.TypeFor[T]()
	if noted[typ] == 0 {
		noted[typ] = typ.NumField()
	}
	return fmt.Sprint(values["a"].A, noted[typ])
}

func forget() {
	time.Sleep(pause)
	mu.Lock()
	defer mu.Unlock()
	clear(values)
	clear(noted)
}

func init() {
`+hooks+"}\n"),
		}
	}
	const two, three = "\tA string\n\tB int\n", "\tC string\n\tA string\n\tB int\n"
	const hooks = "\treload.BeforeTypeChange(func() { panic(\"oops\") })\n\treload.BeforeTypeChange(forget)\n"
	change := func(t *testing.T, hooks string, want Verdict) *Session {
		t.Helper()
		s := startFlags(t, prog(two, hooks), structFields)
		if got := s.Body("/"); got != "x2 true\n" {
			t.Fatal(got)
		}
		step(t, s, "change", map[string]string{"main.go": prog(three, hooks)["main.go"]}, want, "x3 true")
		return s
	}
	t.Run("called", func(t *testing.T) {
		s := change(t, hooks, Patched)
		if !strings.Contains(s.Log(), "a function registered with reload.BeforeTypeChange panicked: oops") {
			t.Errorf("the panic is not in the output:\n%s", s.Log())
		}
	})
	t.Run("removed", func(t *testing.T) { change(t, "\treload.BeforeTypeChange(forget)()\n", Restart) })
	t.Run("too slow", func(t *testing.T) {
		s := change(t, hooks+"\tpause = time.Hour\n", Restart)
		if want := "type changed: main.T, and a function registered with reload.BeforeTypeChange did not return within 2s"; !strings.Contains(s.Log(), want) {
			t.Errorf("hgo did not say %q:\n%s", want, s.Log())
		}
	})
}
