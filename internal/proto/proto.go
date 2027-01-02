// Package proto is the wire format between the hotgraft command and the agent
// running inside the target process: one JSON request and one JSON response
// per connection on a Unix socket.
package proto

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"iter"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Request asks the agent to patch the program: all of it, or nothing.
//
// A patch of one package has it in Object, PkgPath, Funcs, Closures, Values,
// Inits and Init. One of several has them in Packages (see Request.All). The
// agent loads all of their code first, so that one can use what is new in
// another, calls Inits, and then redirects all functions and sets all variables
// at once.
type Request struct {
	Object  string   `json:"object"`
	PkgPath string   `json:"pkg_path"`
	Funcs   []string `json:"funcs"`
	// Closures maps the closures of the code now running to their names in
	// Object, for those that have another one: the compiler numbers them by
	// position. "" means that nothing in Object may take over from it. Funcs
	// has the new names. A function whose signature changed is here too, with
	// "", and in Funcs: that one is another function of the same name.
	Closures map[string]string `json:"closures,omitempty"`
	// Leave are functions of the running code that call one replaced by such a
	// function, with that one. The patch is only good once no goroutine is in
	// an old version of theirs. If one stays, Response.Running names it.
	Leave map[string]string `json:"leave,omitempty"`
	// Left are functions of the running code that no goroutine may be in, in any
	// version, at the moment the patch takes effect. If one stays, the patch is
	// not made, and Response.Error is what the map has for the function.
	Left map[string]string `json:"left,omitempty"`
	// Values are package-level variables to give the initial value that they
	// have in Object (values.go). See Response.Values.
	Values []Value `json:"values,omitempty"`
	// Layouts are the types whose fields changed, if there are any.
	Layouts *Layouts `json:"layouts,omitempty"`
	// Embeds are package-level variables, of any package, whose embedded files
	// changed. What is new is in the file EmbedData. EmbedFiles names the files,
	// each after the import path of its package, for the functions that the
	// program registered with reload.OnEmbedChange. They are called before the
	// answer, which has in Response.Outdated why the program has to restart after
	// all.
	Embeds     []Embed  `json:"embeds,omitempty"`
	EmbedData  string   `json:"embed_data,omitempty"`
	EmbedFiles []string `json:"embed_files,omitempty"`
	// CanEmbed asks whether the program can take Embeds. Such a request patches
	// nothing.
	CanEmbed bool `json:"can_embed,omitempty"`
	// Methods are the types of the program of which the exported methods are not
	// those that it was linked with, by name ("*main.T"), if that changes: with
	// all methods that reflect.Value.MethodByName has to find, or must not
	// find. hgo patch never sets it, since an older agent would take no notice.
	Methods map[string]Lookups `json:"methods,omitempty"`
	// Inits set the new variables whose initial value has to be computed. The
	// agent calls them in this order, once, before the new code takes effect.
	Inits []Init `json:"inits,omitempty"`
	// Init lists packages that Object imports and the program may not have.
	// Those that are new to it are loaded and initialized even if no function
	// needs them: import _ "x" is there for what the init of x does.
	Init []string `json:"init,omitempty"`
	// Packages are the packages of a patch that has more than one. An agent
	// older than this field would take no notice of it, so hgo patch, which
	// can meet one, never sets it.
	Packages []Package `json:"packages,omitempty"`
	// Affected are the import paths of the program's packages whose code can
	// come to run what this request patches: the patched packages, and those
	// that import one, directly or not (a main package as "main" too). If the
	// init of a package that is new to the program calls into one, it would do
	// so before the redirect and could keep what the old code returned, so the
	// agent asks for a restart.
	Affected []string `json:"affected,omitempty"`
	// Archives are compiled packages to take code from when the patch uses
	// something the running program never linked (a std function it never
	// called, a package it never imported).
	Archives []Archive `json:"archives,omitempty"`
	// Find asks which of these symbols the process has. Such a request
	// patches nothing.
	Find []string `json:"find,omitempty"`
	// Still asks which of these functions, all patched, run on in an old
	// version. Such a request patches nothing either.
	Still []string `json:"still,omitempty"`
	// Main asks for Response.Main, for a patch.
	Main bool `json:"main,omitempty"`
	// Patched are the functions that the request patches, by full name (without
	// a symbol's escapes). Once it is applied, the agent calls what the program
	// registered with reload.OnPatch. PKG.init stands for a package of Init,
	// and counts only if this request initializes it.
	Patched []string `json:"patched,omitempty"`
	// Linked are variables, by symbol, that the linker gives a value to
	// (-ldflags -X). One that the program does not have needs a restart: a
	// patch would bring it without that value.
	Linked []string `json:"linked,omitempty"`
	// PatchedVars are the variables that they set, likewise.
	PatchedVars []string `json:"patched_vars,omitempty"`
	// Test is for the program of hgo test: TestRun runs the tests, and is
	// answered with their exit code; TestEnd lets the program exit.
	Test string `json:"test,omitempty"`
	// Vars are package-level variables, with their sizes, for TestRun to look
	// at: Response.Changed has those that have changed since before the first
	// run.
	Vars map[string]int64 `json:"vars,omitempty"`
	// Instance is Response.Instance of the earlier patches, if there were
	// any. A program that is another one by now refuses the request.
	Instance string `json:"instance,omitempty"`
	// Debug asks for Response.Loaded.
	Debug bool `json:"debug,omitempty"`
	// View changes what a debugger reads. Such a request patches nothing.
	View *View `json:"view,omitempty"`
}

// Package is what a patch changes in one package: Funcs, from the object file
// Object, which was compiled for the package PkgPath ("main" for a main
// package), take over from the host's functions of the same names. The fields
// are those of Request.
type Package struct {
	Object   string            `json:"object"`
	PkgPath  string            `json:"pkg_path"`
	Funcs    []string          `json:"funcs"`
	Closures map[string]string `json:"closures,omitempty"`
	Values   []Value           `json:"values,omitempty"`
	Inits    []Init            `json:"inits,omitempty"`
	Init     []string          `json:"init,omitempty"`
}

// All returns the packages that the request patches.
func (r Request) All() []Package {
	if r.PkgPath == "" {
		return r.Packages
	}
	return append([]Package{{r.Object, r.PkgPath, r.Funcs, r.Closures, r.Values, r.Inits, r.Init}}, r.Packages...)
}

// EmbedKind is the type of a variable with embedded files.
type EmbedKind string

const (
	EmbedFS     EmbedKind = "embed.FS"
	EmbedString EmbedKind = "string"
	EmbedBytes  EmbedKind = "[]uint8"
)

// Embed is a variable whose embedded files changed.
type Embed struct {
	Name string    `json:"name"` // the symbol
	Kind EmbedKind `json:"kind"`
	// Old is the EmbedSum of what the variable should have now.
	Old   string      `json:"old"`
	Files []EmbedFile `json:"files"` // one without a name for a string or a []byte
	// Shrinks is as in Value.
	Shrinks bool `json:"shrinks,omitempty"`
}

// EmbedFile is a file in Embed, or a folder, in the order the compiler has them.
type EmbedFile struct {
	Name string `json:"name,omitempty"`
	Size int64  `json:"size"`
	Hash []byte `json:"hash,omitempty"` // as in an embed.FS
	// Off is where the contents are in Request.EmbedData. It is -1 if the
	// variable has the file already, under the same name.
	Off int64 `json:"off"`
}

// EmbedSum sums up the files of an embed.FS. For a string or a []byte, there is
// one without a name, whose hash is that of its contents.
func EmbedSum(files iter.Seq[EmbedFile]) string {
	h := sha256.New()
	for f := range files {
		fmt.Fprintf(h, "%d %s %d %x\n", len(f.Name), f.Name, f.Size, f.Hash)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Layouts are types that get another layout, in all packages of a patch. The
// patch is only good if no value with the old one is left. Only a program that
// started with LayoutEnv set can tell.
type Layouts struct {
	Name   string   `json:"name"`             // the type that the source changed, for messages
	Tags   []string `json:"tags,omitempty"`   // type symbols of which only names or tags changed
	Relaid []string `json:"relaid,omitempty"` // and the others
	// Fit are types that have one of Relaid in them, but are as they were.
	Fit []string `json:"fit,omitempty"`
	// Shapes are types that no code uses from now on, but that values of
	// Relaid may have.
	Shapes []string `json:"shapes,omitempty"`
	// Generics are the generic types that changed, by symbol name without the
	// "type:". Any instance that is not in the other lists has the old layout.
	Generics []string `json:"generics,omitempty"`
	// Early are the packages, by symbol prefix, whose init can make a value.
	Early []string `json:"early,omitempty"`
}

// Lookups are the methods of a type that differ from those in its descriptor.
type Lookups struct {
	New  []string `json:"new,omitempty"`  // those to find as they are in the packages of the patch
	Gone []string `json:"gone,omitempty"` // those not to find, since the source has them no more
}

// LayoutEnv is the variable that tells the agent to be ready for Layouts.
const LayoutEnv = "HOTGRAFT_STRUCT_FIELDS"

// View is a change of the agent's list of files with debug information.
type View struct {
	Files []string `json:"files"`
	// Replace means that Files are all there is, not additions. The agent
	// refuses it while a debugger is attached, which would keep the old ones.
	Replace bool `json:"replace,omitempty"`
}

// The requests of hgo test, and the variable that tells the agent about them.
// Its value ends the output of each run.
const (
	TestRun = "run"
	TestEnd = "end"
	TestEnv = "HOTGRAFT_TEST"
)

// Archive is a compiled package archive (a build-cache .a file).
type Archive struct {
	Path    string `json:"path"`
	PkgPath string `json:"pkg_path"`
}

// Response reports the result. Steps holds per-function details and timings.
type Response struct {
	// Instance tells programs with the same process id apart: one that
	// replaces itself with exec keeps the id, and loses its patches.
	Instance string `json:"instance,omitempty"`

	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
	// Unresolved lists symbols neither the program nor the request provides;
	// the caller can retry with the archives of their packages.
	Unresolved []string `json:"unresolved,omitempty"`
	// Breakpoints lists functions that a debugger has a breakpoint in where
	// the jump goes. The program is as it was, and the request can be sent
	// again once they are cleared.
	Breakpoints []string `json:"breakpoints,omitempty"`
	// NeedsRestart means the patch can never be applied to this process, for
	// example because it needs a package whose initialization never ran.
	NeedsRestart bool     `json:"needs_restart,omitempty"`
	Running      string   `json:"running,omitempty"` // see Request.Leave
	Inited       []string `json:"inited,omitempty"`  // packages this patch initialized
	// Values is the number of variables in the request that have their new
	// value now. An agent older than Request.Values leaves it out.
	Values int      `json:"values,omitempty"`
	Steps  []string `json:"steps,omitempty"`
	Micros int64    `json:"micros"`
	// Found answers Request.Find. For a type ("type:*main.T") it has the names
	// of the methods. Unexported ones follow the symbol prefix of their package
	// ("example.com/app.run").
	Found map[string][]string `json:"found,omitempty"`
	// Still answers Request.Still, with functions that a goroutine is in an old
	// version of, and none in the newest.
	Still []string `json:"still,omitempty"`
	// CanEmbed answers Request.CanEmbed, and OnEmbed tells whether the program
	// registered a function for that.
	CanEmbed bool `json:"can_embed,omitempty"`
	OnEmbed  bool `json:"on_embed,omitempty"`
	// Outdated is why one of those functions could not make the program up to
	// date. The patch is in.
	Outdated string `json:"outdated,omitempty"`
	// Main is where the main goroutine was just before the patch, from the
	// innermost function to main.main. It is empty if that is not known.
	Main []Frame `json:"main,omitempty"`
	// Code is the exit code of the tests, and Changed what Request.Vars asks
	// for, in the answer to TestRun.
	Code     int      `json:"code,omitempty"`
	Changed  []string `json:"changed,omitempty"`
	PoolUsed int64    `json:"pool_used,omitempty"` // bytes of the code pool in use after this patch
	PoolSize int64    `json:"pool_size,omitempty"`
	// Loaded answers Request.Debug, if the patch loaded anything.
	Loaded *Loaded `json:"loaded,omitempty"`
	// Debugged means that a request with View.Replace was refused.
	Debugged bool `json:"debugged,omitempty"`
}

// Loaded is where a patch's module is in memory, for debug information. The
// names are those of symbols.
type Loaded struct {
	List      uint64            `json:"list"` // the agent's list of files with debug information
	Text      uint64            `json:"text"`
	Types     uint64            `json:"types"`
	Funcs     map[string]uint64 `json:"funcs"`
	TypeAddrs map[string]uint64 `json:"type_addrs,omitempty"`
	Globals   map[string]uint64 `json:"globals,omitempty"`
	Jumps     [][2]uint64       `json:"jumps,omitempty"` // from the old code to the new
	// Breakpoints lists the functions with breakpoints in the code that this
	// patch replaced: they don't stop the program any more.
	Breakpoints []string `json:"breakpoints,omitempty"`
}

// RunRequest asks an hgo run, at its RunPath, what it runs, and with Restart to
// build the program and start it again. The answer comes when that is done.
type RunRequest struct {
	Restart bool `json:"restart,omitempty"`
}

// RunResponse is the answer.
type RunResponse struct {
	Dir     string `json:"dir"`             // the folder of the package
	Program int    `json:"program"`         // the process id of the program that runs, or ran last; 0 before the first one
	Error   string `json:"error,omitempty"` // why the program was not started
}

// SocketPath is where the agent of process pid listens: a folder only the
// user can open (see SocketDir).
func SocketPath(pid int) string {
	return filepath.Join(socketDir(), fmt.Sprintf("%d.sock", pid))
}

// FailurePath is where the agent of process pid leaves the reason if it can't
// listen, so hgo does not wait for it.
func FailurePath(pid int) string {
	return filepath.Join(socketDir(), fmt.Sprintf("%d.failed", pid))
}

// RunPath is where hgo run with the process id pid listens, for hgo restart.
func RunPath(pid int) string {
	return filepath.Join(socketDir(), fmt.Sprintf("%d.run", pid))
}

// Runs returns the process ids of the hgo run commands that have a socket. Some
// may have been killed. SocketDir must have accepted the folder.
func Runs() []int {
	ents, _ := os.ReadDir(socketDir())
	var pids []int
	for _, e := range ents {
		if id, ok := strings.CutSuffix(e.Name(), ".run"); ok {
			if pid, err := strconv.Atoi(id); err == nil {
				pids = append(pids, pid)
			}
		}
	}
	return pids
}

// CrashPath is where a program that hgo run with the process id pid started
// writes what the runtime prints when it crashes. hgo makes the file, and removes
// it when the program has ended.
func CrashPath(pid int) string {
	return filepath.Join(socketDir(), fmt.Sprintf("%d.crash", pid))
}

// Sweep removes what processes that were killed left in the socket folder:
// sockets nobody listens on any more. hgo removes its own and the socket of a
// program it ran; a program started without hgo run, or an hgo that was killed
// itself, leaves one. SocketDir must have accepted the folder.
func Sweep() {
	dir := socketDir()
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		id, kind, _ := strings.Cut(e.Name(), ".")
		pid, err := strconv.Atoi(id)
		if err != nil || !slices.Contains([]string{"sock", "failed", "run", "crash"}, kind) {
			continue
		}
		// A process that is just starting has a socket before it listens.
		if fi, err := e.Info(); err != nil || now().Sub(fi.ModTime()) < time.Minute {
			continue
		}
		path := filepath.Join(dir, e.Name())
		if kind == "crash" && running(pid) {
			continue
		}
		if kind == "sock" || kind == "run" {
			c, err := net.DialTimeout("unix", path, time.Second)
			if err == nil {
				c.Close()
				continue
			}
			if !refused(err) {
				continue
			}
		}
		_ = os.Remove(path)
	}
}

var now = time.Now // tests replace it

// running reports whether there is a process with that id.
func running(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false // Windows
	}
	defer p.Release()
	return runtime.GOOS == "windows" || !errors.Is(p.Signal(syscall.Signal(0)), os.ErrProcessDone)
}

// socketDir is $XDG_RUNTIME_DIR/hotgraft when there is such a folder (Linux
// sessions have one, private to the user), otherwise hotgraft-<uid> in the
// temp directory. The variable can outlive the session, or name the folder
// of another user after su.
func socketDir() string {
	if d := os.Getenv("XDG_RUNTIME_DIR"); filepath.IsAbs(d) && ownDir(d) {
		return filepath.Join(d, "hotgraft")
	}
	if uid := os.Getuid(); uid >= 0 {
		return filepath.Join(os.TempDir(), fmt.Sprintf("hotgraft-%d", uid))
	}
	// Windows has no uid; its temp directory is already per-user
	// (%LOCALAPPDATA%\Temp, readable only by the user).
	return filepath.Join(os.TempDir(), "hotgraft")
}

// SocketDir creates the socket folder if needed and checks that only the
// current user can reach it. Anyone who can connect to an agent can load code
// into its process, and on Linux the temp directory is shared, so a folder
// that is a symlink, belongs to someone else or is open to others is refused.
func SocketDir() (string, error) {
	dir := socketDir()
	if err := PrivateDir(dir); err != nil {
		return "", fmt.Errorf("socket folder %w", err)
	}
	return dir, nil
}

// PrivateDir creates the folder dir if needed, and reports an error if anyone
// but the current user can reach what is in it.
func PrivateDir(dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil && !os.IsExist(err) {
		return err
	}
	if err := checkPrivate(dir); err != nil {
		return fmt.Errorf("%s: %w", dir, err)
	}
	return nil
}

// Frame is where a goroutine is in a function: at an offset in its code. If that
// is in a call, it is the last byte of the call; otherwise it is the instruction
// that comes next. Old means in another version than the newest.
type Frame struct {
	Func   string `json:"func"`
	Offset int    `json:"offset"`
	Old    bool   `json:"old,omitempty"`
}
