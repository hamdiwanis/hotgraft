---
layout: home

hero:
  name: '<img class="hg-wordmark" src="/hotgraft/wordmark.svg" alt="hotgraft">'
  text: Hot reload for Go
  tagline: Save a file and your running program picks up the new code in about 50 ms, with every goroutine, connection and in-memory value still in place.
  image:
    src: /mascot.svg
    alt: hotgraft
  actions:
    - theme: brand
      text: Get started
      link: /getting-started
    - theme: alt
      text: How it works
      link: /internals/how-it-works
    - theme: alt
      text: GitHub
      link: https://github.com/hamdiwanis/hotgraft

features:
  - icon: '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M13 2 3 14h9l-1 8 10-12h-9l1-8z"/></svg>'
    title: Fast
    details: Typical patches land in 40–100 ms. One package compile, a function-level diff, and a few milliseconds to load.
  - icon: '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><ellipse cx="12" cy="5" rx="9" ry="3"/><path d="M3 5v14c0 1.66 4 3 9 3s9-1.34 9-3V5"/><path d="M3 12c0 1.66 4 3 9 3s9-1.34 9-3"/></svg>'
    title: State survives
    details: Same process, same PID. Goroutines, sockets, caches and globals carry on. Only the code changes.
  - icon: '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><polyline points="4 17 10 11 4 5"/><line x1="12" y1="19" x2="20" y2="19"/></svg>'
    title: Zero setup
    details: Type hgo run where you'd type go run. Your files, go.mod and go.work are never touched.
  - icon: '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M3 12a9 9 0 1 0 9-9 9.75 9.75 0 0 0-6.74 2.74L3 8"/><path d="M3 3v5h5"/></svg>'
    title: Never worse than a restart
    details: Changes that can't be patched, like an init function or the fields of a struct that is in use, restart the program automatically.
  - icon: '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><polyline points="16 18 22 12 16 6"/><polyline points="8 6 2 12 8 18"/></svg>'
    title: Real Go
    details: Methods, closures, generics, constants, new functions, imports and globals, in any package of your module or workspace.
    link: /guide/what-patches-live
    linkText: What patches live
  - icon: '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="2" y="3" width="20" height="14" rx="2"/><line x1="8" y1="21" x2="16" y2="21"/><line x1="12" y1="17" x2="12" y2="21"/></svg>'
    title: Linux, macOS, Windows
    details: amd64 and arm64 on all three, with Go 1.25, 1.26 and 1.27. Every combination is tested in CI.
    link: /internals/platforms
    linkText: Platforms
---

<div class="hg-home">

## See it in action

<p class="hg-lead">Each save is compiled and patched into the running server in milliseconds. Its counters, connections and caches keep going.</p>

<HotDemo />

## Up and running in a minute

<p class="hg-lead">One binary, no config file and no changes to your code.</p>

<div class="hg-steps">
<div class="hg-step">
<span class="n">1</span>

### Install

```sh
go install github.com/hamdiwanis/hotgraft/cmd/hgo@latest
```

</div>
<div class="hg-step">
<span class="n">2</span>

### Run

```sh
hgo run ./cmd/yourapp
```

</div>
<div class="hg-step">
<span class="n">3</span>

### Edit and save

<p>The change is live in the running program. If it can't be patched, hgo restarts the program for you.</p>
</div>
</div>

## Why not just restart?

<p class="hg-lead">Restart-on-save tools rebuild and restart on every change. That's simple, but each restart throws away what the program had built up.</p>

<div class="hg-compare">
<div>

### Restart on save

- Rebuild and relink the whole binary
- New process: connections dropped, caches cold
- Click back through the app to reach the bug again

</div>
<div class="hot">

### hotgraft

- Compile only the package you changed
- Same process: goroutines, sockets and caches carry on
- Stay right where you were, with the new code

</div>
</div>

<div class="hg-callout">

::: warning Development only
hotgraft is alpha software for the edit-and-run loop. Dev builds turn inlining off and patched code is never freed. Don't point it at production processes.
:::

</div>

</div>
