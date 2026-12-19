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
	_ = fs.Parse(args)
	if *pid == 0 || fs.NArg() != 1 {
		usage()
	}
	dir, err := filepath.Abs(fs.Arg(0))
	if err != nil {
		return err
	}
	s := &session{pid: *pid, builder: &build.Builder{Go: *goBin}, dir: dir}
	s.base = s.basePath()
	var names []string
	if *funcs != "" {
		names = strings.Split(*funcs, ",")
	}
	_, err = s.patch(names)
	return err
}

// session patches one package into one running process and keeps the last
// object it patched (or the baseline) to find changed functions.
type session struct {
	pid     int
	dir     string
	builder *build.Builder
	base    string // object matching the code now running; "" if unknown
	cgo     bool   // the package uses cgo: changes restart instead of patching
}

func (s *session) basePath() string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%d\x00%s", s.pid, s.dir)))
	d, err := os.UserCacheDir()
	if err != nil {
		d = os.TempDir()
	}
	return filepath.Join(d, "hotgraft", "base-"+hex.EncodeToString(h[:8])+".o")
}

func (s *session) outDir() string {
	return filepath.Join(os.TempDir(), fmt.Sprintf("hotgraft-%d-%d", s.pid, time.Now().UnixNano()))
}

// baseline compiles the package as it is now and records it as running code.
func (s *session) baseline() error {
	res, err := s.builder.Compile(s.dir, s.outDir())
	if errors.Is(err, build.ErrCgo) {
		s.cgo = true // every change to it restarts the program
		return nil
	}
	if err != nil {
		return err
	}
	return copyFile(res.Object, s.base)
}

// errNoChange means the package compiled but no function body changed.
var errNoChange = errors.New("no function bodies changed")

// errNeedsRestart means the change cannot be hot-patched (a type or global
// changed shape).
var errNeedsRestart = errors.New("change needs a restart")

// patch compiles the package and patches funcs, or the changed functions if
// funcs is empty. It returns the patched function names.
func (s *session) patch(funcs []string) ([]string, error) {
	if s.cgo {
		fmt.Printf("  %s uses cgo, which cannot be patched\n", s.dir)
		return nil, errNeedsRestart
	}
	t0 := time.Now()
	res, err := s.builder.Compile(s.dir, s.outDir())
	if err != nil {
		return nil, err
	}
	tCompile := time.Since(t0)

	if len(funcs) == 0 {
		if _, err := os.Stat(s.base); err != nil {
			return nil, fmt.Errorf("no baseline object for this process: pass -funcs, or start it with hgo run")
		}
		d, err := diff.Objects(s.base, res.Object, res.PkgPath)
		if err != nil {
			return nil, err
		}
		for _, w := range d.Warnings {
			fmt.Println("  " + w)
		}
		if len(d.Warnings) > 0 {
			return nil, errNeedsRestart
		}
		if len(d.Added) > 0 {
			fmt.Println("  new:", strings.Join(d.Added, ", "))
		}
		if len(d.Changed) == 0 {
			return nil, errNoChange
		}
		funcs = d.Changed
	}
	tDiff := time.Since(t0) - tCompile

	resp, err := s.apply(proto.Request{Object: res.Object, PkgPath: res.PkgPath, Funcs: funcs}, res.ImportCfg)
	if err != nil {
		return nil, err
	}
	if err := copyFile(res.Object, s.base); err != nil {
		return nil, err
	}
	cached := ""
	if res.Cached {
		cached = ", cached"
	}
	fmt.Printf("patched %s: compile %v%s, diff %v, apply %v, total %v, code pool %d KiB\n",
		strings.Join(funcs, ", "), tCompile.Round(time.Millisecond), cached, tDiff.Round(time.Millisecond),
		(time.Duration(resp.Micros) * time.Microsecond).Round(10*time.Microsecond), time.Since(t0).Round(time.Millisecond),
		resp.PoolUsed>>10)
	return funcs, nil
}

// apply sends req to the agent. When the patch uses code the program never
// linked, the agent names the missing symbols; apply then adds the archives
// of their packages (from the build's importcfg) and tries again, since those
// packages can need more packages in turn.
func (s *session) apply(req proto.Request, importcfg string) (*proto.Response, error) {
	var files map[string]string
	added := map[string]bool{}
	for round := 0; ; round++ {
		resp, err := send(s.pid, req)
		if err != nil {
			return nil, err
		}
		if os.Getenv("HOTGRAFT_VERBOSE") != "" {
			for _, st := range resp.Steps {
				fmt.Println("  agent", st)
			}
		}
		switch {
		case resp.OK:
			if len(req.Archives) > 0 {
				var pkgs []string
				for _, a := range req.Archives {
					pkgs = append(pkgs, a.PkgPath)
				}
				fmt.Println("  loaded code from:", strings.Join(pkgs, ", "))
			}
			return resp, nil
		case resp.NeedsRestart:
			fmt.Println("  " + resp.Error)
			return nil, errNeedsRestart
		case len(resp.Unresolved) == 0 || round == 10:
			return nil, fmt.Errorf("agent: %s", resp.Error)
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
			fmt.Println("  needs code the running program does not have:", strings.Join(resp.Unresolved, ", "))
			return nil, errNeedsRestart
		}
	}
}

func send(pid int, req proto.Request) (*proto.Response, error) {
	// Only talk to an agent in a folder no one else can write to.
	if _, err := proto.SocketDir(); err != nil {
		return nil, err
	}
	c, err := net.Dial("unix", proto.SocketPath(pid))
	if err != nil {
		return nil, fmt.Errorf("connect to agent: %w", err)
	}
	defer c.Close()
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
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o644)
}
