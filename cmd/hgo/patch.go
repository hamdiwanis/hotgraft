package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/hamdiwanis/hotgraft/internal/build"
	"github.com/hamdiwanis/hotgraft/internal/diff"
	"github.com/hamdiwanis/hotgraft/internal/proto"
)

func patchCmd(args []string) error {
	fs := flag.NewFlagSet("patch", flag.ExitOnError)
	pid := fs.Int("pid", 0, "process id of the running program")
	funcs := fs.String("funcs", "", "comma-separated functions to patch (default: detect changes)")
	goBin := fs.String("go", "go", "go command; must be the toolchain the program was built with")
	fs.BoolVar(&verbose, "v", verbose, "print timings, loaded packages and code pool use")
	_ = fs.Parse(args)
	if *pid == 0 || fs.NArg() != 1 {
		usage()
	}
	dir, err := filepath.Abs(fs.Arg(0))
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "hotgraft-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	s := &session{pid: *pid, builder: &build.Builder{Go: *goBin}, dir: dir}
	s.base = s.cachedBasePath()
	var funcNames []string
	if *funcs != "" {
		funcNames = strings.Split(*funcs, ",")
	} else if _, err := os.Stat(s.base); err != nil {
		return errors.New("no baseline for this process (an earlier hgo patch of it records one): pass -funcs")
	}
	c, err := s.compile(tmp, nil)
	if err != nil {
		return err
	}
	if funcNames == nil {
		if funcNames, err = s.check(c); err != nil {
			return err
		}
	}
	t0 := time.Now()
	if err := s.apply(c, funcNames); err != nil {
		return err
	}
	done("patched %s · %s", names(funcNames), ms(time.Since(t0)+c.res.Compile))
	return nil
}

// session patches one package into one running process and keeps the last
// object it patched (or the baseline) to find changed functions.
type session struct {
	pid        int
	dir        string
	builder    *build.Builder
	base       string // object matching the code now running; "" if unknown
	cgo        bool   // the package uses cgo: changes restart instead of patching
	importPath string
	imports    []string          // import paths, from the last compilation
	sigs       map[string]string // function signatures of the running code
	api        string            // diff.API of the running code
}

// cachedBasePath is where hgo patch keeps the object of what it last patched
// into a process, from one run to the next.
func (s *session) cachedBasePath() string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%d\x00%s", s.pid, s.dir)))
	return filepath.Join(cacheDir(), "base-"+hex.EncodeToString(h[:8])+".o")
}

// compiled is a package compiled from the files now on disk, not yet
// patched in.
type compiled struct {
	s    *session
	res  *build.Result
	sigs map[string]string
	api  string
}

// compile compiles the package into outDir. overrides are objects to compile
// against instead of the archives go list reports, by import path.
func (s *session) compile(outDir string, overrides map[string]string) (*compiled, error) {
	res, err := s.builder.Compile(s.dir, outDir, overrides)
	if err != nil {
		return nil, err
	}
	c := &compiled{s: s, res: res}
	if c.sigs, err = diff.Signatures(res.Files); err != nil {
		return nil, err
	}
	if c.api, err = diff.API(res.Files); err != nil {
		return nil, err
	}
	return c, nil
}

// baseline compiles the package as it is now and records it as running code.
func (s *session) baseline(outDir string, overrides map[string]string) error {
	c, err := s.compile(outDir, overrides)
	if errors.Is(err, build.ErrCgo) {
		s.cgo = true // every change to it restarts the program
		if imports, err := build.ParseImports(s.dir); err == nil {
			s.imports = imports
		}
		return nil
	}
	if err != nil {
		return err
	}
	return s.accept(c)
}

// accept records c as the code now running.
func (s *session) accept(c *compiled) error {
	if err := copyFile(c.res.Object, s.base); err != nil {
		return err
	}
	s.importPath, s.imports, s.sigs, s.api = c.res.ImportPath, c.res.Imports, c.sigs, c.api
	return nil
}

// errNoChange means the package compiled but no function body changed.
var errNoChange = errors.New("no function bodies changed")

// errNeedsRestart means the change cannot be hot-patched (a type, a global
// or a signature changed, or the agent refused it). Errors that wrap it are
// *restartError, which say why.
var errNeedsRestart = errors.New("change needs a restart")

// restartError is a change that needs a restart, with the reasons.
type restartError struct{ reasons []string }

func (e *restartError) Error() string {
	return errNeedsRestart.Error() + ": " + strings.Join(e.reasons, "; ")
}

func (e *restartError) Is(target error) bool { return target == errNeedsRestart }

// needsRestart returns a restartError for the reasons.
func needsRestart(reasons ...string) error { return &restartError{reasons} }

// reasons returns why err needs a restart.
func reasons(err error) []string {
	var re *restartError
	if errors.As(err, &re) {
		return re.reasons
	}
	return nil
}

// reason shortens a diff warning ("type changed (not supported):
// example.com/app/store.Pair") to "type changed: store.Pair". The
// restart says the rest.
func reason(w string) string {
	i := strings.LastIndex(w, ": ")
	if i < 0 {
		return w
	}
	what, sym := w[:i], w[i+2:]
	if j := strings.Index(what, " ("); j >= 0 {
		what = what[:j]
	}
	return what + ": " + shortName(sym)
}

// check compares c with the running code and returns the functions to patch.
func (s *session) check(c *compiled) ([]string, error) {
	var why []string
	for _, f := range diff.SignatureChanges(s.sigs, c.sigs) {
		why = append(why, "signature changed: "+shortName(c.res.PkgPath+"."+f))
	}
	d, err := diff.Objects(s.base, c.res.Object, c.res.PkgPath)
	if err != nil {
		return nil, err
	}
	for _, w := range d.Warnings {
		why = append(why, reason(w))
	}
	if len(why) > 0 {
		return nil, needsRestart(why...)
	}
	if len(d.Added) > 0 {
		details("new: %s", names(d.Added))
	}
	if len(d.Changed) == 0 {
		return nil, errNoChange
	}
	return d.Changed, nil
}

// apply patches funcs from c into the process and records c as running.
func (s *session) apply(c *compiled, funcs []string) error {
	t0 := time.Now()
	resp, err := s.send(proto.Request{Object: c.res.Object, PkgPath: c.res.PkgPath, Funcs: funcs}, c.res.ImportCfg)
	if err != nil {
		return err
	}
	if err := s.accept(c); err != nil {
		return err
	}
	cached := ""
	if c.res.Cached {
		cached = " (cached)"
	}
	details("%s: compile %s%s, apply %s, total %s, code pool %d KiB", path.Base(c.res.PkgPath), ms(c.res.Compile), cached,
		ms(time.Duration(resp.Micros)*time.Microsecond), ms(time.Since(t0)), resp.PoolUsed>>10)
	return nil
}

// send sends req to the agent. When the patch uses code the program never
// linked, the agent names the missing symbols; send then adds the archives
// of their packages (from the build's importcfg) and tries again, since those
// packages can need more packages in turn.
func (s *session) send(req proto.Request, importcfg string) (*proto.Response, error) {
	var files map[string]string
	added := map[string]bool{}
	for round := 0; ; round++ {
		resp, err := send(s.pid, req)
		if err != nil {
			return nil, err
		}
		if os.Getenv("HOTGRAFT_VERBOSE") != "" {
			for _, st := range resp.Steps {
				detail("agent " + st)
			}
		}
		switch {
		case resp.OK:
			if len(req.Archives) > 0 {
				var pkgs []string
				for _, a := range req.Archives {
					pkgs = append(pkgs, a.PkgPath)
				}
				details("loaded code from %s", strings.Join(pkgs, ", "))
			}
			return resp, nil
		case resp.NeedsRestart:
			return nil, needsRestart(resp.Error)
		case len(resp.Unresolved) == 0 || round == 10:
			return nil, &agentError{resp.Error}
		}
		if files == nil {
			if files, err = build.PackageFiles(importcfg); err != nil {
				return nil, err
			}
		}
		more := 0
		for _, sym := range resp.Unresolved {
			pkg := build.SymbolPackage(sym)
			if file, ok := files[pkg]; ok && !added[pkg] {
				added[pkg] = true
				req.Archives = append(req.Archives, proto.Archive{Path: file, PkgPath: pkg})
				more++
			}
		}
		if more == 0 {
			return nil, needsRestart("needs code the running program does not have: " + names(resp.Unresolved))
		}
	}
}

// agentError is a patch the agent could not apply; the program is unchanged.
type agentError struct{ msg string }

func (e *agentError) Error() string { return "agent: " + e.msg }

func send(pid int, req proto.Request) (*proto.Response, error) {
	// Only talk to an agent in a folder no one else can write to.
	if _, err := proto.SocketDir(); err != nil {
		return nil, err
	}
	c, err := net.DialTimeout("unix", proto.SocketPath(pid), 5*time.Second)
	if err != nil {
		return nil, fmt.Errorf("connect to agent: %w", err)
	}
	defer c.Close()
	// A patch takes milliseconds; a stuck program should not hang hgo.
	_ = c.SetDeadline(time.Now().Add(time.Minute))
	if err := json.NewEncoder(c).Encode(req); err != nil {
		return nil, err
	}
	var resp proto.Response
	if err := json.NewDecoder(c).Decode(&resp); err != nil {
		return nil, fmt.Errorf("read agent response: %w", err)
	}
	return &resp, nil
}

func copyFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o600)
}
