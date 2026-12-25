# Changed struct fields without a restart: decide whether it is worth it

Adding or changing a struct field restarts the program, because values in memory have the old layout.

**What is known.** In a replay of 178 commits, 35 had a type change among their reasons to restart, and for 16 it was the only one. Patching only when no old value is left would save about 8 restarts, and patching changed struct tags about 2. A prototype that searches the heap for old values worked in ordinary programs, but takes about 0.3 s of CPU per GB, and at least five more kinds of hidden references would have to be handled. So it was not built. In many of the other cases a restart is right anyway: the code that would fill the new field has already run.

**Not an option:** growing or moving live objects.

**Possible steps, smallest first**
- [ ] A type that no code has mentioned since startup, such as one declared in one save and changed in the next. Needs no heap search. Not measured how common it is.
- [ ] Struct tags
- [ ] Layout changes when no old value is left
- [ ] Opt-in: `reload.Make(func() T)`, which builds a value again after its type changed

**First:** ask users how often this restart gets in their way. **Done when** there is a decision, and a file here for each step that will be built.
