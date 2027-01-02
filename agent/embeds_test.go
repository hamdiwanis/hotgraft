package agent

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"
	"unsafe"

	"github.com/hamdiwanis/hotgraft/internal/proto"
	"github.com/hamdiwanis/hotgraft/reload"
)

var (
	//go:embed testdata/embed
	embedTree embed.FS
	//go:embed testdata/embed/a.txt
	embedOther embed.FS
	//go:embed testdata/embed/a.txt
	embedText string
	//go:embed testdata/embed/a.txt
	embedRaw []byte
)

const embedPkg = "github.com/hamdiwanis/hotgraft/agent."

// embedFiles are the files of an embed.FS as hgo lists them, from a map with
// their contents by name.
func embedFiles(files map[string]string) []proto.EmbedFile {
	dirs := map[string]bool{}
	var out []proto.EmbedFile
	for name, data := range files {
		sum := sha256.Sum256([]byte(data))
		out = append(out, proto.EmbedFile{Name: name, Size: int64(len(data)), Hash: sum[:16]})
		for d := filepath.ToSlash(filepath.Dir(name)); d != "." && !dirs[d]; d = filepath.ToSlash(filepath.Dir(d)) {
			dirs[d] = true
			out = append(out, proto.EmbedFile{Name: d + "/", Hash: make([]byte, 16)})
		}
	}
	// As the compiler sorts them: by folder, then by name.
	slices.SortFunc(out, func(a, b proto.EmbedFile) int {
		split := func(f proto.EmbedFile) (string, string) {
			d, e := filepath.Split(strings.TrimSuffix(f.Name, "/"))
			return strings.TrimSuffix(filepath.ToSlash(d), "/"), e
		}
		ad, ae := split(a)
		bd, be := split(b)
		if ad == "" {
			ad = "."
		}
		if bd == "" {
			bd = "."
		}
		return cmpOr(strings.Compare(ad, bd), strings.Compare(ae, be))
	})
	return out
}

func cmpOr(a, b int) int {
	if a != 0 {
		return a
	}
	return b
}

// treeRequest is the request that hgo would make when the files of embedTree
// change from was to now.
func treeRequest(t *testing.T, was, now map[string]string) proto.Request {
	t.Helper()
	// What the compiler has for a hash does not matter, only that it differs.
	req := proto.Request{Embeds: []proto.Embed{{Name: embedPkg + "embedTree", Kind: proto.EmbedFS}}}
	e, data := &req.Embeds[0], ""
	e.Files = embedFiles(now)
	old := embedFiles(was)
	if now := fileSum(embedTree); now == fileSumOf(was) {
		e.Old = proto.EmbedSum(asListed(filesIn(embedTree)))
	} else {
		e.Old = proto.EmbedSum(slices.Values(old))
	}
	for i := range e.Files {
		f := &e.Files[i]
		text := now[f.Name]
		if before, ok := was[f.Name]; ok && before == text || strings.HasSuffix(f.Name, "/") && slices.ContainsFunc(old, func(o proto.EmbedFile) bool { return o.Name == f.Name }) {
			f.Off = -1
			for _, o := range filesIn(embedTree) {
				if o.name == f.Name {
					f.Hash = bytes.Clone(o.hash[:])
				}
			}
			continue
		}
		f.Off = int64(len(data))
		data += text
	}
	req.EmbedData = dataFile(t, data)
	return req
}

func filesIn(f embed.FS) []embeddedFile { return **(**[]embeddedFile)(unsafe.Pointer(&f)) }

func fileSum(f embed.FS) string {
	out := map[string]string{}
	for _, f := range filesIn(f) {
		if !strings.HasSuffix(f.name, "/") {
			out[f.name] = f.data
		}
	}
	return fileSumOf(out)
}

func fileSumOf(files map[string]string) string { return fmt.Sprint(files) }

func dataFile(t *testing.T, data string) string {
	t.Helper()
	f := filepath.Join(t.TempDir(), "embedded")
	if err := os.WriteFile(f, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

// textRequest changes embedText or embedRaw.
func textRequest(t *testing.T, name string, kind proto.EmbedKind, was, now string) proto.Request {
	t.Helper()
	old := sha256.Sum256([]byte(was))
	return proto.Request{EmbedData: dataFile(t, now), Embeds: []proto.Embed{{Name: embedPkg + name, Kind: kind,
		Old:     proto.EmbedSum(slices.Values([]proto.EmbedFile{{Size: int64(len(was)), Hash: old[:]}})),
		Files:   []proto.EmbedFile{{Size: int64(len(now))}},
		Shrinks: len(now) < len(was)}}}
}

func read(t *testing.T, f fs.FS, name string) string {
	t.Helper()
	b, err := fs.ReadFile(f, name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

var embedStart = map[string]string{"testdata/embed/a.txt": "one", "testdata/embed/empty.txt": "", "testdata/embed/sub/b.txt": "two"}

func TestEmbeds(t *testing.T) {
	sub, err := fs.Sub(embedTree, "testdata/embed")
	if err != nil {
		t.Fatal(err)
	}
	copied := embedTree
	open, err := embedTree.Open("testdata/embed/a.txt")
	if err != nil {
		t.Fatal(err)
	}
	dir, err := embedTree.Open("testdata/embed")
	if err != nil {
		t.Fatal(err)
	}
	was := embedStart
	for i, now := range []map[string]string{
		{"testdata/embed/a.txt": "changed", "testdata/embed/empty.txt": "", "testdata/embed/sub/b.txt": "two"},
		{"testdata/embed/a.txt": "", "testdata/embed/empty.txt": "x", "testdata/embed/sub/b.txt": "two"},
		{"testdata/embed/a.txt": "a", "testdata/embed/new/deep/c.txt": strings.Repeat("c", 100_000), "testdata/embed/sub/b.txt": "two", "testdata/embed/sub/c.txt": "3"},
		{"testdata/embed/a.txt": "a"},
		embedStart,
	} {
		req := treeRequest(t, was, now)
		apply(t, req)
		was = now
		// What nobody holds is gone, and other values are in its place.
		for range 3 {
			runtime.GC()
			sink = strings.Repeat("garbage", 20_000)
		}
		var names []string
		for name, want := range now {
			names = append(names, name)
			if got := read(t, embedTree, name); got != want {
				t.Errorf("%d: %s is %q, want %q", i, name, got, want)
			}
		}
		if err := fstest.TestFS(copied, names...); err != nil {
			t.Errorf("%d: a copy: %v", i, err)
		}
		if got := read(t, sub, "a.txt"); got != now["testdata/embed/a.txt"] {
			t.Errorf("%d: a folder of it has %q", i, got)
		}
		if got := len(filesIn(embedTree)); got != len(embedFiles(now)) {
			t.Errorf("%d: %d files and folders", i, got)
		}
	}
	if b, err := io.ReadAll(open); err != nil || string(b) != "one" {
		t.Errorf("a file opened before: %q, %v", b, err)
	}
	if ents, err := dir.(fs.ReadDirFile).ReadDir(-1); err != nil || len(ents) != 3 {
		t.Errorf("a folder opened before: %v, %v", ents, err)
	}
	if got := read(t, embedOther, "testdata/embed/a.txt"); got != "one" {
		t.Errorf("another variable: %q", got)
	}

	text, raw := embedText, embedRaw
	before := "one"
	for _, now := range []string{"longer than it was", "x", "", "again", "one"} {
		apply(t, textRequest(t, "embedText", proto.EmbedString, before, now))
		apply(t, textRequest(t, "embedRaw", proto.EmbedBytes, before, now))
		before = now
		runtime.GC()
		sink = strings.Repeat("garbage", 20_000)
		if embedText != now || string(embedRaw) != now || embedRaw == nil || cap(embedRaw) != len(now) {
			t.Errorf("got %q and %q, want %q", embedText, embedRaw, now)
		}
	}
	if text != "one" || string(raw) != "one" {
		t.Errorf("copies from before: %q and %q", text, raw)
	}
}

var sink string

// The variables that the program changed, and what hgo did not expect, stay as
// they are.
func TestEmbedsRefused(t *testing.T) {
	next := map[string]string{"testdata/embed/a.txt": "next"}
	refused := func(what string, req proto.Request, want string) {
		t.Helper()
		text, raw, tree := embedText, string(embedRaw), fileSum(embedTree)
		resp := Apply(req)
		if resp.OK || !resp.NeedsRestart || !strings.Contains(resp.Error, want) {
			t.Errorf("%s: %+v", what, resp)
		}
		if embedText != text || string(embedRaw) != raw || fileSum(embedTree) != tree {
			t.Errorf("%s: something changed", what)
		}
	}
	const changed = "embedded file changed, but the program has changed the variable: " + embedPkg

	saved, savedText, savedRaw := embedTree, embedText, embedRaw
	req := treeRequest(t, embedStart, next)
	embedTree = embed.FS{}
	if resp := Apply(req); resp.OK {
		t.Error("an empty embed.FS got files")
	}
	embedTree = embedOther
	refused("another embed.FS", req, changed+"embedTree")
	embedTree = saved
	refused("other files than expected", treeRequest(t, next, embedStart), changed+"embedTree")

	embedText = strings.Repeat("o", 3)
	refused("another string", textRequest(t, "embedText", proto.EmbedString, "one", "two"), changed+"embedText")
	embedText = "constant"
	refused("another constant", textRequest(t, "embedText", proto.EmbedString, "one", "two"), changed+"embedText")
	embedText = savedText
	embedRaw = []byte("one")
	refused("another slice", textRequest(t, "embedRaw", proto.EmbedBytes, "one", "two"), changed+"embedRaw")
	embedRaw = savedRaw
	embedRaw[0] = 'O'
	refused("an element", textRequest(t, "embedRaw", proto.EmbedBytes, "one", "two"), changed+"embedRaw")
	embedRaw[0] = 'o'

	// One of several: none changes.
	req = textRequest(t, "embedRaw", proto.EmbedBytes, "one", "two")
	req.Embeds = append(req.Embeds, textRequest(t, "embedText", proto.EmbedString, "other", "two").Embeds...)
	refused("one of two", req, changed+"embedText")
	req = textRequest(t, "embedText", proto.EmbedString, "one", "two")
	req.EmbedData = dataFile(t, "t")
	refused("too little data", req, "the new contents are missing")

	// One that the program does not have comes with the code that uses it.
	apply(t, textRequest(t, "missing", proto.EmbedString, "one", "two"))
}

// Goroutines read all the time while the list of files gets longer and shorter:
// they find one of the two, and never half of it. They are in package embed and
// in functions that have an embed.FS.
func TestEmbedsBusy(t *testing.T) {
	small, large := embedStart, map[string]string{"testdata/embed/a.txt": "large"}
	for i := range 500 {
		large[fmt.Sprintf("testdata/embed/%d/f.txt", i)] = fmt.Sprint(i)
	}
	var stop atomic.Bool
	var reads atomic.Int64
	var wg sync.WaitGroup
	for range 2 * runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			files := embedTree
			for !stop.Load() {
				b, err := files.ReadFile("testdata/embed/a.txt")
				if s := string(b); err != nil || s != "one" && s != "large" {
					t.Errorf("read %q, %v", b, err)
					return
				}
				if b, err := files.ReadFile("testdata/embed/499/f.txt"); err == nil && string(b) != "499" {
					t.Errorf("read %q", b)
					return
				}
				ents, err := files.ReadDir("testdata/embed")
				if err != nil || len(ents) != 3 && len(ents) != 501 {
					t.Errorf("%d entries, %v", len(ents), err)
					return
				}
				for n := range 200 { // busy with the variable on the stack
					reads.Add(int64(n & 1))
				}
			}
		})
	}
	for range 50 {
		apply(t, treeRequest(t, small, large))
		apply(t, treeRequest(t, large, small))
	}
	stop.Store(true)
	wg.Wait()
}

func TestOnEmbedChange(t *testing.T) {
	ask := func() proto.Response { return Apply(proto.Request{CanEmbed: true}) }
	if resp := ask(); !resp.OK || !resp.CanEmbed || resp.OnEmbed {
		t.Errorf("without a function: %+v", resp)
	}
	remove := reload.OnEmbedChange(nil)
	if resp := ask(); !resp.OnEmbed {
		t.Errorf("with nil: %+v", resp)
	}
	was := "one"
	save := func(now string) proto.Response {
		t.Helper()
		req := textRequest(t, "embedText", proto.EmbedString, was, now)
		req.EmbedFiles, req.PatchedVars = []string{"example.com/a.txt", "example.com/b.txt"}, []string{"main.text"}
		resp := Apply(req)
		if !resp.OK {
			t.Fatalf("not patched: %s", resp.Error)
		}
		was = now
		return resp
	}
	if resp := save("with nil"); resp.Outdated != "" {
		t.Errorf("with nil: %s", resp.Outdated)
	}
	remove()
	if resp := ask(); resp.OnEmbed {
		t.Error("the function was removed")
	}

	// They are called in order, before those of OnPatch, with the new files.
	callbacksDone(time.Time{})
	calls := make(chan []string, 10)
	defer reload.OnPatch(func(p reload.Patch) { calls <- append([]string{"patch"}, p.Vars...) })()
	remove = reload.OnEmbedChange(func(files []string) bool {
		calls <- append([]string{embedText}, files...)
		files[0] = "mine"
		return true
	})
	if resp := save("first"); resp.Outdated != "" {
		t.Errorf("up to date: %s", resp.Outdated)
	}
	if got, want := next(t, calls), []string{"first", "example.com/a.txt", "example.com/b.txt"}; !slices.Equal(got, want) {
		t.Errorf("called with %q, want %q", got, want)
	}
	if got, want := next(t, calls), []string{"patch", "main.text"}; !slices.Equal(got, want) {
		t.Errorf("then with %q, want %q", got, want)
	}

	defer func(d time.Duration) { embedLimit = d }(embedLimit)
	embedLimit = 50 * time.Millisecond
	hold := make(chan bool)
	for _, tc := range []struct {
		f    func([]string) bool
		want string
	}{
		{func([]string) bool { return false }, "returned false"},
		{func([]string) bool { panic("a mistake in a callback, which this test makes") }, "panicked"},
		{func([]string) bool { runtime.Goexit(); return true }, "ended its goroutine"},
		{func([]string) bool { return <-hold }, "took longer than 50ms"},
	} {
		next := reload.OnEmbedChange(tc.f)
		if resp := save(tc.want); resp.Outdated != "a function registered with reload.OnEmbedChange "+tc.want {
			t.Errorf("%q, want %q", resp.Outdated, tc.want)
		}
		next()
		<-calls
	}
	close(hold)
	select {
	case got := <-calls:
		t.Errorf("the program restarts, but OnPatch was called: %q", got)
	case <-time.After(20 * time.Millisecond):
	}
	remove()
	save("one")
}
