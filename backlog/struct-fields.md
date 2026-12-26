# Make `-struct-fields` useful with common libraries

The experimental flag [`-struct-fields`](../docs/guide/what-patches-live.md#struct-fields) patches changed struct fields if no old value is in use. In a server that uses common libraries, most request and database types restart anyway.

**What is known.** A field was added to a struct in seven small programs, each of which used the type with one library (Go 1.27.5, linux/amd64):

| Library | Result |
|---|---|
| `encoding/json`, `text/template` | patched |
| `encoding/gob`, `gopkg.in/yaml.v3`, `go-playground/validator`, `gin` (through validator), `jmoiron/sqlx` | restarted: `a package may have noted its fields in ...` |

Those libraries keep what they found out about a type, by its `reflect.Type`. The restart is right as long as hgo can't empty these caches. `layoutCaches` in `agent/layouts.go` has the ones it does empty. .NET has a hook for this, `MetadataUpdateHandler`.

**Steps, most useful first**
- [ ] Caches: empty that of `encoding/gob` and those of common libraries, and add a hook to `reload` with which a program or library empties its own. It has to run before the search for old values; `reload.OnPatch` runs after the patch.
- [ ] Memory outside the Go heap: the search doesn't look at C memory or `mmap`, so an old value there could be missed, and new code would read it with the wrong layout. Found by reading the code, not tried. Restart if code that uses the type also uses `unsafe` or cgo.
- [ ] Documentation: `docs/guide/what-patches-live.md` says that all of the standard library sees the new fields, but `encoding/gob` restarts. It should also say what common libraries do. `docs/guide/hgo-test.md` doesn't mention the flag.

**Later, if people use the flag**
- [ ] Generic types, and values too small to find
- [ ] Let a program convert its old values itself, as Live++ does. Only this would keep a cache through a change of its type. A large task.

**Done when** the five programs that restarted patch, each as an end-to-end test, and an old value outside the heap restarts.
