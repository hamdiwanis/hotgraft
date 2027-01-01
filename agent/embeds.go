package agent

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"errors"
	"fmt"
	"iter"
	"os"
	"reflect"
	"slices"
	"strings"
	"unsafe"

	"github.com/hamdiwanis/hotgraft/internal/goloader"
	"github.com/hamdiwanis/hotgraft/internal/proto"
	"github.com/hamdiwanis/hotgraft/internal/trampoline"
)

// A variable with a //go:embed line gets the new contents of its files while
// the world is stopped, as others get new initial values. But there is nothing
// to load: the agent makes the strings and the list of files itself, as the
// compiler would have laid them out (internal/diff/embeds.go).
//
// An embed.FS is a pointer to a slice, and all copies of it have the same one.
// So the slice is changed where it is, in read-only data of the binary, which is
// made writable for that moment. What a goroutine has from before, an open file
// or the entries of a folder, points into the old array, which stays as it was.
//
// The new contents are in the Go heap, and go again when nothing uses them. The
// garbage collector does not look for pointers in read-only data: the agent
// keeps what is there in embedded. It lets go of the old contents only after the
// new ones took their place, with an ordinary assignment, whose write barrier
// tells a garbage collection under way about them.

// embeddedFile mirrors embed.file.
type embeddedFile struct {
	name, data string
	hash       [16]byte
}

// contents is what a variable got.
type contents struct {
	words [3]uintptr // the string or the slice at the address, as it is in memory
	files []embeddedFile
	text  string
	bytes []byte
}

// embedded is what variables got, by the address of the string or the slice.
var embedded = map[uintptr]*contents{}

// canEmbed reports whether package embed is as this file expects it.
func canEmbed() bool {
	fs := reflect.TypeFor[embed.FS]()
	if fs.Kind() != reflect.Struct || fs.NumField() != 1 {
		return false
	}
	p := fs.Field(0).Type
	if p.Kind() != reflect.Pointer || p.Elem().Kind() != reflect.Slice || p.Elem().Elem().Kind() != reflect.Struct {
		return false
	}
	theirs, ours := p.Elem().Elem(), reflect.TypeFor[embeddedFile]()
	if theirs.NumField() != ours.NumField() || theirs.Size() != ours.Size() {
		return false
	}
	for i := range ours.NumField() {
		if a, b := theirs.Field(i), ours.Field(i); a.Name != b.Name || a.Type != b.Type || a.Offset != b.Offset {
			return false
		}
	}
	return true
}

// newEmbed is a variable whose embedded files change.
type newEmbed struct {
	proto.Embed
	at    uintptr // where the string or the slice is
	to    *contents
	holds func() bool
}

// errEmbedChanged means that a variable does not have the files that hgo
// expects.
var errEmbedChanged = errors.New("the program has changed the variable")

// embedFailure says which variable could not get its files.
func embedFailure(name string, err error) error {
	return fmt.Errorf("embedded file changed, but %w: %s", err, strings.ReplaceAll(name, "%2e", "."))
}

// prepareEmbeds returns those of asked that are for variables that the program
// has, and makes their new contents, which are in the file data.
func prepareEmbeds(asked []proto.Embed, data string) ([]*newEmbed, error) {
	if len(asked) == 0 {
		return nil, nil
	}
	if !canEmbed() {
		return nil, errors.New("embedded files are not laid out as expected")
	}
	all, err := os.ReadFile(data)
	if err != nil {
		return nil, err
	}
	var es []*newEmbed
	for _, a := range asked {
		addr := variable(a.Name)
		if addr == 0 {
			continue // code that uses it will load it with its new files
		}
		e := &newEmbed{Embed: a}
		if err := e.prepare(addr, all); err != nil {
			return nil, embedFailure(a.Name, err)
		}
		es = append(es, e)
	}
	return es, nil
}

// prepare looks at what the variable at addr has, and makes what it gets.
func (e *newEmbed) prepare(addr uintptr, data []byte) error {
	known, err := imageOf(e.Name)
	if err != nil {
		return err
	}
	image := &old{known: known}
	for _, f := range e.Files {
		if f.Off >= 0 && (f.Off+f.Size > int64(len(data)) || f.Size < 0) {
			return errors.New("the new contents are missing")
		}
	}
	if e.Kind != proto.EmbedFS && (len(e.Files) != 1 || e.Files[0].Off < 0) {
		return errors.New("the new contents are missing")
	}
	// The variable may hold anything by now. Its words are read one by one, so
	// they belong together only if they are the ones from before, or lead to
	// memory of the image.
	word := func(p uintptr) uintptr { return *(*uintptr)(unsafe.Pointer(p)) }
	e.to = &contents{}
	switch e.Kind {
	case proto.EmbedFS:
		e.at = word(addr)
		if at := variable(e.Name + ".files"); at != 0 && at != e.at || !image.has(e.at, unsafe.Sizeof(e.to.words)) {
			return errEmbedChanged
		}
		words := [3]uintptr{word(e.at), word(e.at + 8), word(e.at + 16)}
		if was := embedded[e.at]; was != nil && was.words != words ||
			was == nil && (words[0] != e.at+24 || words[1] != words[2] || words[1] > 1<<32 || !image.has(words[0], words[1]*unsafe.Sizeof(embeddedFile{}))) {
			return errEmbedChanged
		}
		files := unsafe.Slice((*embeddedFile)(unsafe.Pointer(words[0])), words[1])
		if proto.EmbedSum(asListed(files)) != e.Old {
			return errEmbedChanged
		}
		if e.to.files, err = filesOf(e.Files, files, data); err != nil {
			return err
		}
		e.to.words = *(*[3]uintptr)(unsafe.Pointer(&e.to.files))
		e.holds = func() bool {
			return word(addr) == e.at && *(*[3]uintptr)(unsafe.Pointer(e.at)) == words
		}
	case proto.EmbedString, proto.EmbedBytes:
		e.at = addr
		words := [3]uintptr{word(addr), word(addr + 8)}
		if e.Kind == proto.EmbedBytes {
			words[2] = word(addr + 16)
		}
		if was := embedded[addr]; was != nil && was.words != words ||
			was == nil && (!image.has(words[0], words[1]) || e.Kind == proto.EmbedBytes && words[1] != words[2]) {
			return errEmbedChanged
		}
		// The program can write to the elements of a []byte at any time.
		now := unsafe.Slice((*byte)(unsafe.Pointer(words[0])), words[1])
		was := now
		if e.Kind == proto.EmbedBytes {
			was = bytes.Clone(now)
		}
		sum := sha256.Sum256(was)
		if proto.EmbedSum(slices.Values([]proto.EmbedFile{{Size: int64(len(was)), Hash: sum[:]}})) != e.Old {
			return errEmbedChanged
		}
		f := e.Files[0]
		text := data[f.Off:][:f.Size:f.Size]
		if e.Kind == proto.EmbedBytes {
			e.to.bytes = append(make([]byte, 0, len(text)), text...)
			e.to.bytes = slices.Clip(e.to.bytes)
			e.to.words = *(*[3]uintptr)(unsafe.Pointer(&e.to.bytes))
			e.holds = func() bool { return *(*[3]uintptr)(unsafe.Pointer(addr)) == words && bytes.Equal(now, was) }
			break
		}
		e.to.text = unsafe.String(unsafe.SliceData(text), len(text))
		*(*string)(unsafe.Pointer(&e.to.words)) = e.to.text
		e.holds = func() bool { return *(*[2]uintptr)(unsafe.Pointer(addr)) == [2]uintptr(words[:2]) }
	default:
		return fmt.Errorf("it is an unknown kind of variable, %s", e.Kind)
	}
	return nil
}

// asListed returns the files as hgo lists them.
func asListed(files []embeddedFile) iter.Seq[proto.EmbedFile] {
	return func(yield func(proto.EmbedFile) bool) {
		for i := range files {
			if f := &files[i]; !yield(proto.EmbedFile{Name: f.name, Size: int64(len(f.data)), Hash: f.hash[:]}) {
				return
			}
		}
	}
}

// filesOf makes the list of an embed.FS. Files that it has already are in was,
// and the contents of the others in data.
func filesOf(files []proto.EmbedFile, was []embeddedFile, data []byte) ([]embeddedFile, error) {
	at := make(map[string]int, len(was))
	for i, f := range was {
		at[f.name] = i
	}
	out := make([]embeddedFile, 0, len(files))
	for _, f := range files {
		n := embeddedFile{name: f.Name}
		if len(f.Hash) != len(n.hash) {
			return nil, errors.New("a file has no hash")
		}
		copy(n.hash[:], f.Hash)
		if f.Off < 0 {
			i, ok := at[f.Name]
			if !ok || was[i].hash != n.hash || int64(len(was[i].data)) != f.Size {
				return nil, errEmbedChanged
			}
			n.name, n.data = was[i].name, was[i].data
		} else if text := data[f.Off:][:f.Size]; len(text) > 0 {
			n.data = unsafe.String(&text[0], len(text))
		}
		out = append(out, n)
	}
	return out, nil
}

// placeEmbeds returns what to write so that the variables have their new files,
// and makes the memory writable until restore is called.
func placeEmbeds(es []*newEmbed) (vs []trampoline.Value, restore func(), err error) {
	var undo []func() error
	restore = func() {
		for _, f := range slices.Backward(undo) { // two can be on a page
			_ = f() // it stays writable then
		}
	}
	for _, e := range es {
		v := trampoline.Value{Name: e.Name, Addr: e.at, New: uintptr(unsafe.Pointer(&e.to.words)), Size: unsafe.Sizeof(e.to.words), Shrinks: e.Shrinks, Holds: e.holds}
		switch e.Kind {
		case proto.EmbedFS:
			v.Files = true
			f, err := goloader.UnprotectData(hostData, e.at, v.Size)
			if err != nil {
				restore()
				return nil, nil, embedFailure(e.Name, err)
			}
			undo = append(undo, f)
		case proto.EmbedString:
			v.Size = 16
		}
		vs = append(vs, v)
	}
	return vs, restore, nil
}

// record keeps what the variable has now.
func (e *newEmbed) record() {
	embedded[e.at] = e.to
	tests.set(e.Name)
}
