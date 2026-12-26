# Make `-struct-fields` cover more

The experimental flag [`-struct-fields`](../docs/guide/what-patches-live.md#struct-fields) patches changed struct fields if no old value is in use. Common libraries, generic code, and memory outside the heap, are done. What is left:

**If people use the flag**
- [ ] Types that are generic themselves (`type Page[T any] struct`), and values too small to find
- [ ] Let a program convert its old values itself, as Live++ does. Only this would keep a cache through a change of its type. A large task.

**Known gap.** A package can keep what it knows about a type at an index computed from the type's address, as `goccy/go-json` did before v0.11. The search can't see that, and new code would use the wrong fields. The guide says so.
