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
		{"gob, registered", "\t\"bytes\"\n\t\"encoding/gob\"\n\t\"sync\"", `
var once sync.Once

func register() { gob.Register(new(T)) }

func use() string {
	once.Do(register)
	var b bytes.Buffer
	var in, out any = &T{A: "x", B: 7}, nil
	err := gob.NewEncoder(&b).Encode(&in)
	if err == nil {
		err = gob.NewDecoder(&b).Decode(&out)
	}
	return fmt.Sprintf("%+v %v", out, err)
}
`, [3]string{`&{A:x B:7} <nil>`, `&{C: A:x B:7} <nil>`, `&{A:x B:7 C:} <nil>`}},
		{"gorm", "\t\"gorm.io/gorm\"\n\t\"gorm.io/gorm/utils/tests\"", `
var db = func() *gorm.DB {
	db, err := gorm.Open(tests.DummyDialector{}, &gorm.Config{DryRun: true, SkipDefaultTransaction: true})
	if err != nil {
		panic(err)
	}
	return db
}()

func use() string {
	in := db.Create(&T{A: "x", B: 7}).Statement
	out := db.Where(&T{B: 7}).Find(&[]T{}).Statement
	return fmt.Sprintf("%s %q %s %v", in.SQL.String(), in.Vars, out.SQL.String(), out.Vars)
}
`, [3]string{"INSERT INTO `ts` (`a`,`b`) VALUES (?,?) [\"x\" '\\a'] SELECT * FROM `ts` WHERE `ts`.`b` = ? [7]",
			"INSERT INTO `ts` (`c`,`a`,`b`) VALUES (?,?,?) [\"\" \"x\" '\\a'] SELECT * FROM `ts` WHERE `ts`.`b` = ? [7]",
			"INSERT INTO `ts` (`a`,`b`,`c`) VALUES (?,?,?) [\"x\" '\\a' \"\"] SELECT * FROM `ts` WHERE `ts`.`b` = ? [7]"}},
		{"gorilla", "\t\"github.com/gorilla/schema\"", `
var enc, dec = schema.NewEncoder(), schema.NewDecoder()

func use() string {
	form := map[string][]string{}
	err := enc.Encode(&T{A: "x", B: 7}, form)
	var out T
	if err == nil {
		err = dec.Decode(&out, map[string][]string{"A": {"y"}, "B": {"8"}})
	}
	return fmt.Sprintf("%v %+v %v", form, out, err)
}
`, [3]string{`map[A:[x] B:[7]] {A:y B:8} <nil>`, `map[A:[x] B:[7] C:[]] {C: A:y B:8} <nil>`, `map[A:[x] B:[7] C:[]] {A:y B:8 C:} <nil>`}},
		{"json-iterator", "\t\"github.com/json-iterator/go\"", `
var std = jsoniter.ConfigCompatibleWithStandardLibrary

func use() string {
	b, err := std.Marshal(O{1, &T{A: "x", B: 7}})
	var o O
	if err == nil {
		err = jsoniter.Unmarshal([]byte("{\"t\":{\"a\":\"y\",\"b\":8}}"), &o)
	}
	return fmt.Sprintf("%s %+v %v", b, *o.T, err)
}
`, [3]string{`{"n":1,"t":{"a":"x","b":7}} {A:y B:8} <nil>`, `{"n":1,"t":{"c":"","a":"x","b":7}} {C: A:y B:8} <nil>`, `{"n":1,"t":{"a":"x","b":7,"c":""}} {A:y B:8 C:} <nil>`}},
		{"pgx", "\t\"github.com/jackc/pgx/v5\"\n\t\"github.com/jackc/pgx/v5/pgconn\"", `
// rows is what a query returned.
type rows struct {
	pgx.Rows
	n int
}

func (r *rows) Close()     {}
func (r *rows) Err() error { return nil }
func (r *rows) Next() bool { r.n++; return r.n == 1 }

func (r *rows) FieldDescriptions() []pgconn.FieldDescription {
	return []pgconn.FieldDescription{{Name: "a"}, {Name: "b"}}
}

func (r *rows) Scan(to ...any) error {
	if s, ok := to[0].(pgx.RowScanner); ok {
		return s.ScanRow(r)
	}
	*to[0].(*string), *to[1].(*int) = "x", 7
	return nil
}

func use() string {
	ts, err := pgx.CollectRows(&rows{}, pgx.RowToStructByNameLax[T])
	return fmt.Sprintf("%+v %v", ts, err)
}
`, [3]string{`[{A:x B:7}] <nil>`, `[{C: A:x B:7}] <nil>`, `[{A:x B:7 C:}] <nil>`}},
		{"go-json v0.12", "\t\"github.com/goccy/go-json\"", `
func use() string {
	b, err := json.Marshal(O{1, &T{A: "x", B: 7}})
	var o O
	if err == nil {
		err = json.Unmarshal([]byte("{\"t\":{\"a\":\"y\",\"b\":8}}"), &o)
	}
	return fmt.Sprintf("%s %+v %v", b, *o.T, err)
}
`, [3]string{`{"n":1,"t":{"a":"x","b":7}} {A:y B:8} <nil>`, `{"n":1,"t":{"c":"","a":"x","b":7}} {C: A:y B:8} <nil>`, `{"n":1,"t":{"a":"x","b":7,"c":""}} {A:y B:8 C:} <nil>`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mod := files["go.mod"]
			if tc.name == "go-json v0.12" {
				mod = strings.Replace(mod, "goccy/go-json v0.10.5", "goccy/go-json v0.12.0", 1)
			}
			prog := func(fields string) map[string]string {
				return map[string]string{"go.mod": mod, "go.sum": files["go.sum"],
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
// keepsValues are the hooks in the guide, under "Keeping values".
const keepsValues = `
var (
	mu    sync.Mutex
	users = map[int]*T{}
	saved []byte
)

func init() {
	reload.BeforeTypeChange(save)
	reload.OnPatch(func(reload.Patch) { load() })
}

func save() {
	mu.Lock()
	defer mu.Unlock()
	if users == nil { // it can be called several times
		return
	}
	data, err := json.Marshal(users)
	if err != nil {
		log.Print(err) // the values stay, and the program restarts
		return
	}
	saved, users = data, nil
}

func load() {
	mu.Lock()
	defer mu.Unlock()
	if users == nil {
		if err := json.Unmarshal(saved, &users); err != nil {
			log.Print(err)
			users = map[int]*T{}
		}
	}
}

func use() string {
	for ready := false; !ready; time.Sleep(time.Millisecond) {
		mu.Lock()
		ready = users != nil
		mu.Unlock()
	}
	mu.Lock()
	defer mu.Unlock()
	for i := len(users); i < 1000; i++ {
		users[i] = &T{A: fmt.Sprint(os.Getpid()), B: i}
	}
	b, err := json.Marshal(users[7])
	return fmt.Sprintf("%s %d %v", b, len(users), err)
}
`

// TestKeepValues changes the type of values that the program writes down before
// and reads after.
func TestKeepValues(t *testing.T) {
	const module = "github.com/hamdiwanis/hotgraft"
	prog := func(fields string) map[string]string {
		return map[string]string{
			"go.mod":  "module example.com/app\n\ngo 1.25\n\nrequire " + module + " v0.0.0\n\nreplace " + module + " => " + filepath.ToSlash(root) + "\n",
			"main.go": serve("\t\"encoding/json\"\n\t\"log\"\n\t\"sync\"\n\t\"time\"\n\n\t\""+module+"/reload\"", "use()", "type T struct {\n"+fields+"}\n"+keepsValues),
		}
	}
	s := startFlags(t, prog("\tA string\n\tB int\n"), structFields)
	first := s.Body("/") // with the process id
	pid := strings.TrimSuffix(strings.TrimPrefix(first, `{"A":"`), `","B":7} 1000 <nil>`+"\n")
	if strings.ContainsAny(pid, `"{} `) {
		t.Fatal(first)
	}
	change := func(name, fields, want string) {
		t.Helper()
		step(t, s, name, map[string]string{"main.go": prog(fields)["main.go"]}, Patched, want+" 1000 <nil>")
	}
	change("new field", "\tC []int\n\tA string\n\tB int\n", `{"C":null,"A":"`+pid+`","B":7}`)
	change("removed", "\tB int\n\tA string\n", `{"B":7,"A":"`+pid+`"}`)
}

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
		if want := "type changed: main.T, and the functions registered with reload.BeforeTypeChange did not return within 2s"; !strings.Contains(s.Log(), want) {
			t.Errorf("hgo did not say %q:\n%s", want, s.Log())
		}
	})
}
