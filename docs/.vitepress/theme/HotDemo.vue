<script setup lang="ts">
// HotDemo loops a save-and-patch cycle: the greeting in main.go is retyped,
// hgo patches it, and the running app answers with the new text while its
// visit counter and uptime carry on, because the process never restarts.
import { onMounted, onBeforeUnmount, ref, computed } from 'vue'

const words = ['Hello', 'Hey', 'Howdy', 'Welcome']
const word = ref(words[0])
const live = ref(words[0])
const typing = ref(false)
const dirty = ref(false)
const flash = ref(false)
const visits = ref(1284)
const uptime = ref(2 * 3600 + 17 * 60 + 41)
const lines = ref<{ id: number; text: string; kind: string }[]>([
  { id: 1, text: '$ hgo run ./cmd/server', kind: 'cmd' },
  { id: 2, text: 'hgo: watching ./cmd/server, 5 package(s) (pid 41210)', kind: 'dim' },
])

let seq = 3
let next = 1
let timers: number[] = []
let tick = 0
let alive = true
let visible = false
let running = false
const reduced = typeof window !== 'undefined' && window.matchMedia('(prefers-reduced-motion: reduce)').matches

const clock = computed(() => {
  const s = uptime.value
  const p = (n: number) => String(n).padStart(2, '0')
  return `${p(Math.floor(s / 3600))}:${p(Math.floor(s / 60) % 60)}:${p(s % 60)}`
})

const wait = (ms: number) => new Promise<void>((r) => timers.push(window.setTimeout(r, ms)))

function log(text: string, kind = '') {
  lines.value.push({ id: seq++, text, kind })
  if (lines.value.length > 6) lines.value.splice(1, lines.value.length - 6)
}

async function cycle() {
  if (running) return
  running = true
  while (alive && visible) {
    await wait(1400)
    const target = words[next]
    next = (next + 1) % words.length
    typing.value = true
    while (word.value.length > 0) {
      word.value = word.value.slice(0, -1)
      await wait(55)
    }
    for (const c of target) {
      word.value += c
      await wait(85)
    }
    typing.value = false
    dirty.value = true
    await wait(350)
    dirty.value = false
    log('# saved main.go', 'note')
    await wait(300)
    const ms = 38 + Math.floor(Math.random() * 20)
    log(`patched main.hello: compile ${ms - 8}ms, diff 1ms, apply 5ms`)
    await wait(180)
    log(`hgo: 1 function(s) live in ${ms}ms`, 'ok')
    live.value = target
    flash.value = true
    await wait(900)
    flash.value = false
    await wait(1600)
  }
  running = false
}

let io: IntersectionObserver | undefined
const root = ref<HTMLElement>()

onMounted(() => {
  tick = window.setInterval(() => {
    uptime.value++
    visits.value += 1 + Math.floor(Math.random() * 3)
  }, 1000)
  if (reduced) return
  io = new IntersectionObserver(([e]) => {
    visible = e.isIntersecting
    if (visible) cycle()
  })
  if (root.value) io.observe(root.value)
})

onBeforeUnmount(() => {
  alive = false
  window.clearInterval(tick)
  timers.forEach((t) => window.clearTimeout(t))
  io?.disconnect()
})
</script>

<template>
  <div ref="root" class="hot-demo">
    <div class="pane editor">
      <div class="bar">
        <span class="dots"><i /><i /><i /></span>
        <span class="tab" :class="{ dirty }">main.go</span>
      </div>
      <pre><code><span class="k">func</span> <span class="f">hello</span>(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get(<span class="s">"name"</span>)
	fmt.Fprintf(w, <span class="s">"<span class="edit" :class="{ typing }">{{ word }}</span>, %s!"</span>, name)
}</code></pre>
    </div>

    <div class="pane term">
      <div class="bar">
        <span class="dots"><i /><i /><i /></span>
        <span class="tab">terminal</span>
      </div>
      <TransitionGroup name="line" tag="div" class="out">
        <div v-for="l in lines" :key="l.id" :class="l.kind">{{ l.text }}</div>
      </TransitionGroup>
    </div>

    <div class="pane app" :class="{ flash }">
      <div class="bar">
        <span class="dots"><i /><i /><i /></span>
        <span class="url">localhost:8080/?name=gopher</span>
      </div>
      <div class="body">
        <Transition name="swap" mode="out-in">
          <div :key="live" class="greet">{{ live }}, gopher!</div>
        </Transition>
        <div class="stats">
          <div><b>{{ visits.toLocaleString('en-US') }}</b><span>visits in memory</span></div>
          <div><b>{{ clock }}</b><span>uptime</span></div>
          <div><b>41210</b><span>same PID</span></div>
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.hot-demo {
  display: grid;
  gap: 14px;
  grid-template-columns: minmax(0, 1fr);
  max-width: 1024px;
  margin: 0 auto;
  font-family: var(--vp-font-family-mono);
}
@media (min-width: 900px) {
  .hot-demo {
    grid-template-columns: minmax(0, 1.15fr) minmax(0, 1fr);
    grid-template-rows: auto auto;
  }
  .editor { grid-column: 1; grid-row: 1; }
  .term { grid-column: 1; grid-row: 2; }
  .app { grid-column: 2; grid-row: 1 / span 2; }
}
.pane {
  border-radius: 12px;
  overflow: hidden;
  background: #111114;
  border: 1px solid #26262c;
  box-shadow: 0 20px 50px -24px rgba(0, 0, 0, 0.5);
  color: #d4d4d8;
  font-size: 13px;
}
.bar {
  display: flex;
  align-items: center;
  gap: 12px;
  padding: 10px 14px;
  background: #1a1a1f;
  border-bottom: 1px solid #26262c;
  font-size: 12px;
  color: #8b8b94;
}
.dots { display: inline-flex; gap: 6px; }
.dots i { width: 10px; height: 10px; border-radius: 50%; background: #3a3a42; }
.dots i:nth-child(1) { background: #ff5f57; }
.dots i:nth-child(2) { background: #febc2e; }
.dots i:nth-child(3) { background: #28c840; }
.tab { position: relative; padding-right: 14px; }
.tab::after {
  content: '';
  position: absolute;
  right: 0;
  top: 50%;
  width: 7px;
  height: 7px;
  margin-top: -3.5px;
  border-radius: 50%;
  background: transparent;
  transition: background 0.2s;
}
.tab.dirty::after { background: #ff9a3d; }
pre {
  margin: 0;
  padding: 16px 18px;
  overflow-x: auto;
  line-height: 1.7;
  background: transparent;
}
.k { color: #ff7b72; }
.f { color: #d2a8ff; }
.s { color: #a5d6ff; }
.edit {
  background: rgba(255, 121, 0, 0.18);
  color: #ffb066;
  border-radius: 3px;
  padding: 0 1px;
}
.edit.typing { box-shadow: 2px 0 0 #ff9a3d; animation: caret 0.8s steps(1) infinite; }
@keyframes caret { 50% { box-shadow: 2px 0 0 transparent; } }

.out {
  padding: 14px 18px;
  min-height: 168px;
  line-height: 1.75;
  white-space: pre;
  overflow: hidden;
}
.out .cmd { color: #ff9a3d; }
.out .dim { color: #8b8b94; }
.out .note { color: #6b6b75; font-style: italic; }
.out .ok { color: #4ade80; }
.line-enter-active { transition: all 0.35s ease; }
.line-leave-active { transition: all 0.2s ease; position: absolute; }
.line-enter-from { opacity: 0; transform: translateY(8px); }
.line-leave-to { opacity: 0; }
.line-move { transition: transform 0.3s ease; }

.app .body {
  display: flex;
  flex-direction: column;
  justify-content: center;
  gap: 28px;
  padding: 28px 24px;
  height: calc(100% - 39px);
  min-height: 220px;
  font-family: var(--vp-font-family-base);
}
.greet {
  font-size: clamp(26px, 4vw, 38px);
  font-weight: 700;
  letter-spacing: -0.02em;
  color: #fafafa;
  text-align: center;
}
.app { transition: border-color 0.4s, box-shadow 0.4s; }
.app.flash {
  border-color: #ff8f26;
  box-shadow: 0 0 0 4px rgba(255, 121, 0, 0.18), 0 20px 60px -20px rgba(255, 121, 0, 0.55);
}
.swap-enter-active, .swap-leave-active { transition: all 0.3s ease; }
.swap-enter-from { opacity: 0; transform: translateY(10px) scale(0.98); filter: blur(4px); }
.swap-leave-to { opacity: 0; transform: translateY(-10px); filter: blur(4px); }
.stats {
  display: grid;
  grid-template-columns: repeat(3, 1fr);
  gap: 10px;
}
.stats div {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 2px;
  padding: 10px 6px;
  border-radius: 10px;
  background: #1a1a1f;
}
.stats b {
  font-family: var(--vp-font-family-mono);
  font-size: 15px;
  color: #ff9a3d;
  font-variant-numeric: tabular-nums;
}
.stats span { font-size: 11px; color: #8b8b94; text-align: center; }
.url {
  min-width: 0;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
@media (max-width: 640px) {
  .pane { font-size: 11px; }
  pre, .out { padding: 12px 14px; }
  .out { min-height: 150px; }
  .stats b { font-size: 13px; }
}
</style>
