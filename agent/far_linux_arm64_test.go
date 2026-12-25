package agent

import (
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"unsafe"

	"github.com/hamdiwanis/hotgraft/internal/proto"
	"github.com/hamdiwanis/hotgraft/internal/testprog"
)

// New assembly calls functions out of the reach of a branch, as all calls of
// libc are on macOS.
func TestAssemblyCallsFar(t *testing.T) {
	patch(t, "Greet", `"hello "`, `"goodbye "`) // reads the symbols
	const size, fixed = 4096, 0x100000          // MAP_FIXED_NOREPLACE
	at := (hostSyms[progPkg+".leaf"] + 2<<30) &^ (1<<16 - 1)
	far, _, errno := syscall.RawSyscall6(syscall.SYS_MMAP, at, size, syscall.PROT_READ|syscall.PROT_WRITE,
		syscall.MAP_ANON|syscall.MAP_PRIVATE|fixed, ^uintptr(0), 0)
	if errno != 0 || far != at {
		t.Fatalf("mmap at %#x: %#x, %v", at, far, errno)
	}
	defer syscall.RawSyscall(syscall.SYS_MUNMAP, far, size, 0)
	code := unsafe.Slice((*byte)(unsafe.Pointer(far)), size) //nolint:govet // not the collector's
	for i, op := range []uint32{
		0x528009A0, // MOVW $77, R0
		0xB9000BE0, // MOVW R0, 8(RSP): the result
		0xD65F03C0, // RET
	} {
		binary.LittleEndian.PutUint32(code[4*i:], op)
	}
	if _, _, errno := syscall.RawSyscall(syscall.SYS_MPROTECT, far, size, syscall.PROT_READ|syscall.PROT_EXEC); errno != 0 {
		t.Fatal(errno)
	}
	const callee = "example.com/far.callee"
	hostSyms[callee] = far
	defer delete(hostSyms, callee)

	dir := t.TempDir()
	for name, data := range map[string]string{
		"go.mod": "module example.com/far\n",
		"far.go": "package far\n\nfunc Call() int32\n",
		"far.s":  "TEXT ·Call(SB), 4, $0-4\n\tJMP ·callee(SB)\n", // 4 is NOSPLIT
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	list := exec.Command("go", "list", "-export", "-f", "{{.Export}}")
	list.Dir = dir
	object, err := list.Output()
	if err != nil {
		t.Fatal(err)
	}
	req := request(t, "Busy", "import (", "import (\n\t_ \"unsafe\"", "leaf() + 1", `int(far())
}

//go:linkname far example.com/far.Call
func far() int32

func more() int {
	return 0`)
	req.Archives = []proto.Archive{{PkgPath: "example.com/far", Path: strings.TrimSpace(string(object))}}
	apply(t, req)
	defer apply(t, request(t, "Busy"))
	if got := testprog.Busy(testprog.NewBox(1)); got != 77 {
		t.Errorf("%d, want 77", got)
	}
}
