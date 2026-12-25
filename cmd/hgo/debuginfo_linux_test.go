package main

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hamdiwanis/hotgraft/internal/build"
	"github.com/hamdiwanis/hotgraft/internal/goloader/toolchain/goobj"
	"github.com/hamdiwanis/hotgraft/internal/proto"
)

func TestDebugInfoFlags(t *testing.T) {
	r := &runner{tmp: "/tmp/a b", flags: &buildFlags{values: map[string]string{}}}
	if got := r.debugInfoFlags(); got != "" {
		t.Errorf("without -debug: %q", got)
	}
	if r.prepareDebugInfo("", nil) != nil {
		t.Error("debug information without -debug")
	}
	r.flags.debug = true
	got := r.debugInfoFlags()
	if want := " -compressdwarf=false '-X=" + agentPkg + ".debugInfo=/tmp/a b/debug-0/program'"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	r.builds++
	if r.debugInfoFlags() == got {
		t.Error("the go command does not build the same program again")
	}
	for name, change := range map[string]func(){
		"a folder with a quote": func() { r.tmp = "/tmp/it's" },
		"-o":                    func() { r.tmp, r.flags.values["o"] = "/tmp/a", "app" },
	} {
		change()
		if want, err := r.debugInfoWanted(); want || err == nil || r.debugInfoFlags() != "" {
			t.Errorf("%s: %v, %v, %q", name, want, err, r.debugInfoFlags())
		}
	}
}

// Whatever is wrong with the debug information, hgo goes on.
func TestDebugInfoFails(t *testing.T) {
	dir := t.TempDir()
	r := &runner{flags: &buildFlags{debug: true}, tmp: dir, dir: dir, bin: filepath.Join(dir, "app")}
	if err := os.WriteFile(r.bin, []byte("no program"), 0o700); err != nil {
		t.Fatal(err)
	}
	if d := r.prepareDebugInfo(r.bin, map[string]string{dir: "app"}); d != nil {
		t.Errorf("debug information of a file that is no program: %+v", d)
	}
	if b, err := os.ReadFile(r.bin); err != nil || !slices.Equal(b, []byte("no program")) {
		t.Errorf("the program was changed: %q, %v", b, err)
	}
	// What the rest of hgo does with it then.
	r.debugInfoStarted(nil)
	r.debugInfo.patched(proto.Request{}, &proto.Response{OK: true})
	r.debugInfo.changed("main", "")
	r.debugInfo.remove()
	r.updateDebugInfo()
}

// debugProgram is a program built as hgo run -debug does, with a stand-in for
// the agent's package, and the object of its main package.
func debugProgram(t *testing.T) (r *runner, object string) {
	t.Helper()
	dir := t.TempDir()
	for name, content := range map[string]string{
		"go.mod":         "module " + hotgraftModule + "\n\ngo 1.25\n",
		"main.go":        "package main\n\nimport \"" + agentPkg + "\"\n\nfunc main() { agent.Run() }\n",
		"agent/agent.go": "package agent\n\nvar debugDynamic [4]uint64\n\nfunc Run() { println(debugDynamic[0]) }\n",
	} {
		file := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	tmp := t.TempDir()
	r = &runner{flags: &buildFlags{debug: true}, tmp: tmp, dir: dir, bin: filepath.Join(tmp, "app"), dev: &devBuild{}, sigs: make(chan os.Signal, 1),
		goBin: filepath.Join(runtime.GOROOT(), "bin", "go")}
	t.Setenv("GOTOOLCHAIN", "local")
	if err := r.build(r.bin); err != nil {
		t.Fatal(err)
	}
	r.builder = &build.Builder{Go: r.goBin, GCFlags: r.flags.gcflags()}
	if _, err := r.builder.Load(dir); err != nil {
		t.Fatal(err)
	}
	res, err := r.builder.Compile(t.Context(), dir, t.TempDir(), nil, 1)
	if err != nil {
		t.Fatal(err)
	}
	return r, res.Object
}

// damaged returns a copy of an object in which the first symbol's name is much
// longer than the file. Reading it panics.
func damaged(t *testing.T, object string) string {
	t.Helper()
	b, err := os.ReadFile(object)
	if err != nil {
		t.Fatal(err)
	}
	start := bytes.Index(b, []byte(goobj.Magic))
	blocks := start + len(goobj.Magic) + len(goobj.FingerprintType{}) + 4
	symbols := start + int(binary.LittleEndian.Uint32(b[blocks+4*goobj.BlkSymdef:]))
	copy(b[symbols:], "\xff\xff\xff\xff")
	file := filepath.Join(t.TempDir(), "damaged.o")
	if err := os.WriteFile(file, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

// A mistake in reading what the compiler wrote is a panic. It must not end hgo,
// and with it the program. From then on, debuggers that attach see none of the
// program's packages, since what they would see is not kept up to date.
func TestDebugInfoPanics(t *testing.T) {
	short(t, &agentCheck, 10*time.Millisecond)
	r, object := debugProgram(t)
	bad := damaged(t, object)
	pristine, err := os.ReadFile(r.bin)
	if err != nil {
		t.Fatal(err)
	}
	request := proto.Request{PkgPath: "main", Object: bad}
	loaded := &proto.Response{OK: true, Loaded: &proto.Loaded{}}
	for name, tc := range map[string]struct {
		base string
		then func(d *debugInfo)
	}{
		"object at the start":  {bad, func(*debugInfo) {}},
		"object of a patch":    {object, func(d *debugInfo) { d.patched(request, loaded) }},
		"object of the update": {object, func(d *debugInfo) { d.changed("main", bad) }},
	} {
		t.Run(name, func(t *testing.T) {
			var views []proto.View
			debugged := false
			pid := answerAs(t, func(req proto.Request) proto.Response {
				if req.View == nil || req.Instance != "it" {
					t.Errorf("request %+v", req)
					return proto.Response{}
				}
				views = append(views, *req.View)
				if debugged = !debugged; debugged {
					return proto.Response{Debugged: true} // the first time
				}
				return proto.Response{OK: true}
			})
			if err := os.WriteFile(r.bin, pristine, 0o700); err != nil {
				t.Fatal(err)
			}
			r.builds++
			r.debugInfo.remove()
			if r.debugInfo = r.prepareDebugInfo(r.bin, map[string]string{r.dir: hotgraftModule}); r.debugInfo == nil {
				t.Fatal("no debug information")
			}
			r.app = &process{cmd: &exec.Cmd{Process: &os.Process{Pid: pid}}, instance: "it", done: make(chan struct{})}
			r.sessions = map[string]*session{r.dir: {pkgPath: "main", base: tc.base, debugInfo: r.debugInfo}}
			out := stderr(t, func() {
				r.debugInfoStarted(r.app)
				tc.then(r.debugInfo)
				for range 4 {
					r.updateDebugInfo()
				}
				// The next patches.
				r.debugInfo.patched(request, loaded)
				r.debugInfo.changed("main", bad)
				r.updateDebugInfo()
			})
			if n := strings.Count(out, "a debugger won't see patched code until the program restarts"); n != 1 || !strings.Contains(out, "a mistake in hgo: runtime error: ") {
				t.Errorf("printed %q", out)
			}
			// The second one is for the debugger that was there at the first.
			if want := []proto.View{{Replace: true}, {Replace: true}}; !reflect.DeepEqual(views, want) {
				t.Errorf("got the views %+v, want %+v", views, want)
			}
			if r.debugInfo.works() {
				t.Error("later patches ask for more")
			}
		})
	}
}

// Damage to the program's own debug information is noticed before anything in
// its file changes.
func TestDebugInfoDamagedProgram(t *testing.T) {
	r, _ := debugProgram(t)
	pristine, err := os.ReadFile(r.bin)
	if err != nil {
		t.Fatal(err)
	}
	f, err := elf.NewFile(bytes.NewReader(pristine))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".debug_info", ".debug_abbrev", ".symtab", ".strtab", ".shstrtab"} {
		s := f.Section(name)
		b := slices.Clone(pristine)
		for i := range min(s.Size, 1<<12) {
			b[s.Offset+i] = 0xff
		}
		if err := os.WriteFile(r.bin, b, 0o700); err != nil {
			t.Fatal(err)
		}
		r.builds++
		var d *debugInfo
		out := stderr(t, func() { d = r.prepareDebugInfo(r.bin, map[string]string{r.dir: hotgraftModule}) })
		if d != nil {
			d.remove()
			if name == ".debug_info" {
				t.Error("there is debug information without any")
			}
			continue // these may not be of importance
		}
		if !strings.Contains(out, "a debugger won't see patched code: ") {
			t.Errorf("%s: printed %q", name, out)
		}
		if now, err := os.ReadFile(r.bin); err != nil || !slices.Equal(now, b) {
			t.Errorf("%s: the program was changed: %v", name, err)
		}
		if _, err := os.Stat(filepath.Dir(r.debugInfoFile())); err == nil {
			t.Errorf("%s: files are left", name)
		}
	}
}

// A program that ended, or replaced itself, right after a patch does not take
// the files. That is no news: the main loop says what happened.
func TestDebugInfoGone(t *testing.T) {
	short(t, &instanceTimeout, 100*time.Millisecond)
	pid := answerAs(t, func(proto.Request) proto.Response {
		return proto.Response{Instance: "new", Error: "another program"}
	})
	d := func(instance string) *debugInfo {
		return &debugInfo{pending: true, app: &process{cmd: &exec.Cmd{Process: &os.Process{Pid: pid}}, instance: instance, done: make(chan struct{})}}
	}
	replaced, refused, ended := d("old"), d("new"), d("new")
	if out := stderr(t, replaced.update); out != "" || !replaced.over {
		t.Errorf("replaced: printed %q", out)
	}
	if out := stderr(t, refused.update); !strings.Contains(out, "another program") || refused.over {
		t.Errorf("refused: printed %q", out)
	}
	ended.app.cmd.Process.Pid = 1 << 30
	close(ended.app.done)
	if out := stderr(t, ended.update); out != "" || !ended.over {
		t.Errorf("ended: printed %q", out)
	}
}
